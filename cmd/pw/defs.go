package main

// Definitions (watch, role, job) and the things a person names by id: pw define, pw list, pw pause,
// pw resume, pw fire, pw retire, and the resolver pw show uses too.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// defRow is one version of a watch, a job or a role (GET /v1/defs).
type defRow struct {
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Name    string          `json:"name"`
	Version int             `json:"version"`
	Body    string          `json:"body"`
	State   string          `json:"state"`
	Trial   json.RawMessage `json:"trial"`
	At      time.Time       `json:"at"`
	Doc     town.Role       `json:"doc"` // a role's header: about, connections, model, quiet
}

// thing is what an argument names: its id, its kind and the name or workflow id the API knows it by.
type thing struct{ ID, Kind, Ref string }

var idShape = regexp.MustCompile(`^(work|run|item|watch|role|job|connection|record)-[0-9]+$`)

// resolve finds what arg names: an id the town issued (work-7, run-12, item-4, watch-3, role-2,
// job-1, connection-3, record-812), or the name of a watch, role or job where only one of them has
// it. kinds, when given, are the kinds the command takes.
func resolve(cmd *cobra.Command, arg string, kinds ...string) (thing, error) {
	x := thing{ID: strings.ToLower(arg)}
	var ref client.IDRef
	switch {
	case strings.HasPrefix(x.ID, "playbook/"):
		x.Kind, x.Ref = "playbook", x.ID
	case idShape.MatchString(x.ID) && strings.HasPrefix(x.ID, "record-"):
		x.Kind, x.Ref = "record", x.ID
	case idShape.MatchString(x.ID):
		if do(cmd, http.MethodGet, "/v1/id/"+x.ID, nil, &ref) != nil {
			return x, exitErr(ExitError, "no such id: %s", x.ID)
		}
		x.Kind, x.Ref = ref.Kind, ref.Ref
	default:
		var ds []defRow
		if err := do(cmd, http.MethodGet, "/v1/defs", nil, &ds); err != nil {
			return x, err
		}
		ds = slices.DeleteFunc(ds, func(d defRow) bool { return d.Name != arg || len(kinds) > 0 && !slices.Contains(kinds, d.Kind) })
		if len(ds) == 0 {
			return x, exitErr(ExitError, "nothing is named %s: give an id (pw list)", arg)
		} else if len(ds) > 1 {
			return x, exitErr(ExitError, "%s names %s and %s: give the id", arg, ds[0].ID, ds[1].ID)
		}
		x = thing{ds[0].ID, ds[0].Kind, ds[0].Name}
	}
	if len(kinds) > 0 && !slices.Contains(kinds, x.Kind) {
		return x, exitErr(ExitError, "%s is a %s; this takes a %s", x.ID, x.Kind, strings.Join(kinds, " or a "))
	}
	return x, nil
}

// fileKind is the kind a definition's file says it is: a watch is a script (#!), a job's and a
// role's header names it (# pw-job:, # pw-role:).
var fileKind = regexp.MustCompile(`\A#!|(?m)\A(?:# .*\n)*?# pw-(job|role):`)

func newDefine() *cobra.Command {
	return &cobra.Command{
		Use:   "define <file>",
		Short: "Propose a watch or a job, or set a role, from its file: a watch is tried once, and a proposal waits for pw reply <item> approve",
		Long: "The file says what it is: a watch is a script (#!/bin/sh or #!/usr/bin/env python3, its header in\n" +
			"# key: value lines), a job starts with # pw-job: <name>, a role with # pw-role: <name>.\n\n" +
			"A watch or a job becomes the next version of its name, proposed; you approve it with pw reply <item>\n" +
			"approve (or reject), and only then does it run on its schedule. A watch is tried once first, and its\n" +
			"approval opens when the trial ran; define an unchanged watch again to try it again. A role is set at\n" +
			"once: its new version is what the next step with that role reads. pw show <role> prints a role in this\n" +
			"form: save it, edit it, define it.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			out, body, m := cmd.OutOrStdout(), string(b), fileKind.FindStringSubmatch(string(b))
			switch {
			case m == nil:
				return exitErr(ExitError, "%s is not a watch (#! first), a job (# pw-job:) or a role (# pw-role:)", args[0])
			case m[1] == "role":
				var rs []town.Role
				if err := do(cmd, http.MethodPut, "/v1/roles", map[string]string{"body": body}, &rs); err != nil {
					return err
				}
				r, _ := town.ParseRole(body, &town.Config{})
				if i := slices.IndexFunc(rs, func(x town.Role) bool { return x.Name == r.Name }); i >= 0 {
					fmt.Fprintf(out, "%s (role %s) is at version %d: the next step with this role reads it\n", rs[i].Short, r.Name, rs[i].Version)
				}
				return nil
			}
			var d defRow
			if err := do(cmd, http.MethodPost, "/v1/defs", map[string]string{"kind": cmp.Or(m[1], town.WatchKind), "body": body}, &d); err != nil {
				return err
			}
			fmt.Fprintf(out, "proposed %s (%s %s) v%d\n", d.ID, d.Kind, d.Name, d.Version)
			if d.Kind == town.WatchKind {
				if err := trial(cmd, d.Name, args[0]); err != nil {
					return err
				}
			}
			// the proposal's wait opens on the core's queue: its item comes within a moment
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				var ws []client.Wait
				if err := do(cmd, http.MethodGet, "/v1/inbox", nil, &ws); err != nil {
					return err
				}
				if i := slices.IndexFunc(ws, func(w client.Wait) bool { return w.Work == fmt.Sprintf("proposal:%s/%s@%d", d.Kind, d.Name, d.Version) }); i >= 0 {
					fmt.Fprintf(out, "approval asked: pw reply %s approve (or reject)\n", ws[i].Item)
					return nil
				}
			}
			fmt.Fprintln(out, "approval asked: its item comes into pw inbox")
			return nil
		},
	}
}

// trialLine is a watch's trial in a line or two.
func trialLine(raw json.RawMessage) string {
	var tr struct {
		OK            bool
		Findings      int
		Output, Error string
	}
	switch json.Unmarshal(raw, &tr); {
	case len(raw) == 0 || string(raw) == "null":
		return "not tried yet (define it again)"
	case !tr.OK:
		return "FAILED: " + tr.Error
	case tr.Findings == 0:
		return "ok, nothing found (nothing is wrong right now)"
	}
	return fmt.Sprintf("ok, %d findings:\n%s", tr.Findings, strings.TrimRight(tr.Output, "\n"))
}

// trial tries a watch's proposed version once and waits for it (start, then poll), up to two minutes.
func trial(cmd *cobra.Command, name, file string) error {
	fmt.Fprintln(cmd.OutOrStdout(), "trying it once...")
	var res struct {
		Tick string `json:"tick"`
		Done bool   `json:"done"`
		Def  defRow `json:"def"`
	}
	for deadline := time.Now().Add(2 * time.Minute); !res.Done; {
		if time.Now().After(deadline) {
			fmt.Fprintf(cmd.OutOrStdout(), "still running: its result comes with pw show %s, or pw define %s tries it again\n", name, file)
			return exitErr(ExitRunning, "the trial is still running")
		}
		if err := do(cmd, http.MethodPost, "/v1/defs/watch/"+url.PathEscape(name)+"/trial", map[string]any{"wait": 25, "tick": res.Tick}, &res); err != nil {
			return err
		}
	}
	line := trialLine(res.Def.Trial)
	fmt.Fprintln(cmd.OutOrStdout(), line)
	if !strings.HasPrefix(line, "ok") {
		return exitErr(ExitError, "the trial failed: fix the script and define it again")
	}
	return nil
}

var listKinds = []string{"watch", "job", "role", "work", "connection", "playbook", "runner"}

func newList() *cobra.Command {
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:       "list [watch|job|role|work|connection|playbook|runner]",
		Short:     "The watches, jobs, roles, live Works, connections, playbooks and runners; one kind, or all of them grouped",
		Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
		ValidArgs: listKinds,
		RunE: func(cmd *cobra.Command, args []string) error {
			kinds, got, lines := listKinds, map[string]any{}, map[string][]string{}
			if len(args) == 1 {
				kinds = args
			}
			var ds []defRow
			for _, k := range kinds {
				var err error
				switch k {
				case "work":
					var ws []client.Work
					err, got[k] = do(cmd, http.MethodGet, "/v1/work", nil, &ws), &ws
					for _, x := range ws {
						var st struct{ Phase string }
						var runs map[string]json.RawMessage
						json.Unmarshal(x.State, &st)
						json.Unmarshal(x.Progress, &runs)
						lines[k] = append(lines[k], fmt.Sprintf("%-14s %s · %s · %d runs · %d waits · %s ago\n               %s", x.ID, x.Source, st.Phase,
							len(runs), len(x.Waits), ago(x.StartedAt), line(x.Title)))
					}
				case "connection":
					var cs []client.Connection
					err, got[k] = do(cmd, http.MethodGet, "/v1/connections", nil, &cs), &cs
					for _, c := range cs {
						if c.State == "active" || all {
							lines[k] = append(lines[k], fmt.Sprintf("%-14s %-8s %s · %s · %s · changes %s · %d commands, %d stopped in 7 days", c.ID, c.State,
								cmp.Or(c.Label, c.Target, c.Name), c.Name, c.Tool, c.Changes, c.Calls7d, c.Refused7d)+" · held by "+c.Runner)
						}
					}
				case "runner":
					var rs []client.Runner
					err, got[k] = do(cmd, http.MethodGet, "/v1/runners", nil, &rs), &rs
					for _, r := range rs {
						seen := "never seen"
						if r.Seen != nil {
							seen = "seen " + ago(*r.Seen) + " ago"
						}
						lines[k] = append(lines[k], fmt.Sprintf("%-14s %-7s %s%s · serves %s · holds %s%s", r.Name, r.Where, seen,
							map[bool]string{true: " · " + r.State}[r.State != "" && r.State != "active"], strings.Join(r.Serves, ", "),
							cmp.Or(strings.Join(r.Holds, ", "), "nothing"), map[bool]string{true: fmt.Sprintf(" · %d calls waiting for it", r.Waiting)}[r.Waiting > 0]))
					}
				case "playbook":
					var ls []client.Level
					err, got[k] = do(cmd, http.MethodGet, "/v1/levels", nil, &ls), &ls
					for _, l := range ls {
						lines[k] = append(lines[k], fmt.Sprintf("%-30s %-8s %s\n%31s%s", l.Playbook, l.Level, l.Title, "", l.Why))
					}
				default:
					if ds == nil {
						err = do(cmd, http.MethodGet, "/v1/defs", nil, &ds)
					}
					mine := slices.DeleteFunc(slices.Clone(ds), func(d defRow) bool { return d.Kind != k })
					for _, d := range mine {
						lines[k] = append(lines[k], fmt.Sprintf("%-14s %-24s v%-3d %s%s", d.ID, d.Name, d.Version, d.State, map[bool]string{true: " · " + d.Doc.About}[d.Doc.About != ""]))
					}
					got[k] = mine
				}
				if err != nil {
					return err
				}
			}
			out := cmd.OutOrStdout()
			if asJSON && len(args) == 1 {
				return json.NewEncoder(out).Encode(got[args[0]])
			} else if asJSON {
				return json.NewEncoder(out).Encode(got)
			}
			for i, k := range kinds {
				if len(args) == 0 {
					fmt.Fprintf(out, "%s%s\n", map[bool]string{true: "\n"}[i > 0], map[string]string{"watch": "Watches", "job": "Jobs", "role": "Roles",
						"work": "Live Works", "connection": "Connections", "playbook": "Playbooks, at the level each has earned", "runner": "Runners"}[k])
				}
				fmt.Fprintln(out, cmp.Or(strings.Join(lines[k], "\n"), "none"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "also the revoked connections")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON: one kind's list, or each kind's under its name")
	return cmd
}

// defVerb is pause, resume, fire or retire of what an id or a name names.
func defVerb(verb, short string, kinds ...string) *cobra.Command {
	var reason string
	cmd := &cobra.Command{
		Use: verb + " <id|name>", Short: short, Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			x, err := resolve(cmd, args[0], kinds...)
			if err != nil {
				return err
			}
			var body any
			if reason != "" {
				body = map[string]string{"reason": reason}
			}
			var d struct {
				Run, State string
				Version    int
			}
			out := cmd.OutOrStdout()
			switch verb {
			case "retire":
				err = do(cmd, http.MethodDelete, "/v1/roles/"+url.PathEscape(x.Ref), nil, nil)
				d.State = "retired: no new step may name it"
			default:
				err = do(cmd, http.MethodPost, client.DefControl(verb, x.ID, x.Kind, x.Ref).Path, body, &d)
			}
			if err == nil && verb == "fire" {
				fmt.Fprintf(out, "fired %s (%s %s): run %s\n", x.ID, x.Kind, x.Ref, d.Run)
			} else if err == nil {
				fmt.Fprintf(out, "%s (%s %s)%s: %s\n", x.ID, x.Kind, x.Ref, map[bool]string{true: fmt.Sprintf(" v%d", d.Version)}[d.Version > 0], d.State)
			}
			return err
		},
	}
	if verb == "pause" {
		cmd.Flags().StringVar(&reason, "reason", "", "why, in a few words; the Activity tab shows it beside the pause")
	}
	return cmd
}

func newDefVerbs() []*cobra.Command {
	return []*cobra.Command{
		defVerb("pause", "Pause a watch or a job: its schedule fires no ticks until pw resume (--reason: shown on the page)", "watch", "job"),
		defVerb("resume", "Resume a paused watch or job: its schedule ticks again", "watch", "job"),
		defVerb("fire", "Fire a watch's or a job's schedule now, as at a tick (it must be active, the town running)", "watch", "job"),
		defVerb("retire", "Retire a role: no new step may name it", "role"),
	}
}
