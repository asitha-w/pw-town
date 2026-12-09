package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// inboxRow is a row as GET /v1/inbox returns it.
type inboxRow struct {
	ID        string    `json:"id"`
	Thread    string    `json:"thread"`
	Kind      string    `json:"kind"`
	Addressee string    `json:"addressee"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Author    string    `json:"author"`
	Options   []string  `json:"options"`
	Command   string    `json:"command"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
	Short     string    `json:"short"`
	About     string    `json:"about"` // its Thread's title
	Ask       string    `json:"ask"`
	Link      string    `json:"link"`
}

func age(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// line is one row: `N7 direction-shop-12 direction 12m "<Thread or title>"`, then what it asks,
// the pull request of a merge and the command that answers it, each on a line of its own.
func (r inboxRow) line() string {
	s := fmt.Sprintf("%s%s %s %s %q", tag(r.Short), r.ID, r.Kind, age(r.CreatedAt), clean(cmp.Or(r.About, r.Title), 110))
	if r.State != "open" {
		s += " (" + r.State + ")"
	}
	return s + asks(r.Ask, r.Link, r.Command, "    ")
}

// asks is what an inbox item asks, the pull request a merge is about and the command that answers
// it, each on its own line after indent; the first two are their author's text, cleaned.
func asks(ask, link, command, indent string) string {
	s := ""
	if ask != "" {
		s += "\n" + indent + "asks: " + clean(ask, 200)
	}
	if link != "" {
		s += "\n" + indent + "pull request: " + clean(link, 200)
	}
	if command != "" {
		s += "\n" + indent + "→ " + command
	}
	return s
}

func listInbox(ctx context.Context, c *client.Client, q url.Values) ([]inboxRow, error) {
	var rows []inboxRow
	_, err := c.Do(ctx, http.MethodGet, "/v1/inbox?"+q.Encode(), nil, &rows)
	return rows, err
}

func printRows(w io.Writer, rows []inboxRow, asJSON bool) {
	if asJSON {
		if rows == nil {
			rows = []inboxRow{}
		}
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.Encode(rows)
		return
	}
	for _, r := range rows {
		fmt.Fprintln(w, r.line())
	}
}

func newInbox() *cobra.Command {
	var asJSON, all, wait bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "inbox [--json] [--all] [--wait [--timeout 55m]]",
		Short: "What waits on you, oldest first, each with the command that answers it",
		Long: "Open inbox items for your session and for the overseer. --all adds items closed in the last 7 days.\n" +
			"--wait waits for a new item and prints it (exit 0), or exits 5 at the timeout with no output.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			ctx, w := cmd.Context(), cmd.OutOrStdout()
			q := url.Values{}
			if all {
				q.Set("all", "1")
			}
			if !wait {
				rows, err := listInbox(ctx, c, q)
				if err != nil {
					return err
				}
				if len(rows) == 0 && !asJSON {
					fmt.Fprintln(w, "Nothing waits on you.")
				}
				printRows(w, rows, asJSON)
				return nil
			}
			q.Set("wait", "25") // the first wait starts at the core's now; each answer carries the next cursor
			for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
				rows, err := listInbox(ctx, c, q)
				if _, refused := err.(*client.Error); refused {
					return err // the core answered: a bad token or a bad request does not get better
				} else if err != nil {
					time.Sleep(5 * time.Second) // the core restarting: keep watching
					continue
				}
				if len(rows) > 0 {
					printRows(w, rows, asJSON)
					return nil
				}
				if n := c.LastHeader().Get("X-Pw-Now"); n != "" {
					q.Set("since", n)
				}
			}
			return exitErr(ExitRunning, "")
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	cmd.Flags().BoolVar(&all, "all", false, "also items closed in the last 7 days")
	cmd.Flags().BoolVar(&wait, "wait", false, "wait for a new item")
	cmd.Flags().DurationVar(&timeout, "timeout", 55*time.Minute, "with --wait: how long")
	cmd.AddCommand(&cobra.Command{
		Use: "show <rq>", Short: "One inbox item in full (the body is written by its author)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			var r inboxRow
			if _, err := c.Do(cmd.Context(), http.MethodGet, "/v1/inbox/"+url.PathEscape(args[0]), nil, &r); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "%s%s  %s  %s  thread %s  %s ago\n%s\n", tag(r.Short), r.ID, r.Kind, r.State, r.Thread, age(r.CreatedAt), r.Title)
			if r.About != "" {
				fmt.Fprintf(w, "about: %s\n", clean(r.About, 200))
			}
			if r.Body != "" {
				fmt.Fprintf(w, "\n--- written by %s ---\n%s\n--- end ---\n", r.Author, r.Body)
			}
			if len(r.Options) > 0 {
				fmt.Fprintf(w, "options: %s\n", strings.Join(r.Options, " | "))
			}
			if r.Link != "" {
				fmt.Fprintf(w, "pull request: %s\n", clean(r.Link, 200))
			}
			if r.Command != "" {
				fmt.Fprintf(w, "answer: %s\n", r.Command)
			}
			return nil
		},
	}, &cobra.Command{
		Use: "done <rq>", Short: "Mark done what an answer or a watch asked of you (approval, merge, direction)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/inbox/"+url.PathEscape(args[0])+"/done", nil, args[0]+" done")
		},
	})
	return cmd
}

func newReply() *cobra.Command {
	return &cobra.Command{
		Use: "reply <rq> \"<text>\"", Short: "Answer a question (or a plan or runner item) in the inbox; never an approval",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return post(cmd, "/v1/inbox/"+url.PathEscape(args[0])+"/reply", map[string]string{"text": args[1]}, "replied to "+args[0])
		},
	}
}

type threadRow struct {
	ID       string          `json:"id"`
	Key      string          `json:"key"`
	Title    string          `json:"title"`
	State    string          `json:"state"` // live | gone
	Seen     bool            `json:"seen"`
	Work     string          `json:"work"` // idle | investigating | waiting
	Standing bool            `json:"standing"`
	Findings int             `json:"findings"`
	LastSeen time.Time       `json:"last_seen_at"`
	Answer   *string         `json:"answer"`
	Details  json.RawMessage `json:"details"`
	// Investigation is the running or last investigation.
	Investigation *string `json:"investigation"`
	Note          string  `json:"note"`
	Theme         string  `json:"theme"`
}

// threadMarks is how a Thread reads in a list: live or gone, seen or unseen, and the town's work on it.
func threadMarks(state string, seen bool, work string) string {
	s := state + " · unseen"
	if seen {
		s = state + " · seen"
	}
	if work != "" && work != "idle" {
		s += " · " + work
	}
	return s
}

func newThreads() *cobra.Command {
	var state string
	var unseen, asJSON, flat bool
	cmd := &cobra.Command{
		Use: "threads [--state live|gone] [--unseen] [--flat]", Short: "The Threads: incidents and questions the town works on, by theme", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var ts []threadRow
			q := url.Values{}
			if state != "" {
				q.Set("state", state)
			}
			if unseen {
				q.Set("seen", "false")
			}
			path := "/v1/threads"
			if len(q) > 0 {
				path += "?" + q.Encode()
			}
			if err := do(cmd, http.MethodGet, path, nil, &ts); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(ts)
			}
			if len(ts) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "No Threads.")
			}
			if !flat {
				rows := make([]client.ThreadRow, len(ts))
				for i, t := range ts {
					rows[i] = client.ThreadRow{ID: t.ID, Title: t.Title, State: t.State, Seen: t.Seen, Work: t.Work, Theme: t.Theme}
				}
				printThemes(cmd.OutOrStdout(), rows)
				return nil
			}
			for _, t := range ts {
				fmt.Fprintf(cmd.OutOrStdout(), "%-10s %-28s %4s  %s  (%s)\n", t.ID, threadMarks(t.State, t.Seen, t.Work), age(t.LastSeen), t.Title, t.Key)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&flat, "flat", false, "one list, newest first, not grouped by theme")
	cmd.Flags().StringVar(&state, "state", "", "live or gone, comma-separated (default: the live ones and the ones not yet seen)")
	cmd.Flags().BoolVar(&unseen, "unseen", false, "only the Threads you have not seen")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func newThread() *cobra.Command {
	threadID := &cobra.Command{Use: "thread", Short: "One Thread: show, say something to the Mayor in it, mark it seen, open"}
	postThread := func(cmd *cobra.Command, path string, body any) error {
		var t threadRow
		if err := do(cmd, http.MethodPost, path, body, &t); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s %s: %s\n", t.ID, threadMarks(t.State, t.Seen, t.Work), t.Title)
		if t.Note != "" {
			fmt.Fprintln(cmd.OutOrStdout(), t.Note)
		}
		return nil
	}
	var key, ask string
	open := &cobra.Command{
		Use: "open \"<title>\" [--key k] [--ask \"...\"]", Short: "Open a Thread (or get the one with the same key)", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return postThread(cmd, "/v1/threads", map[string]string{"title": args[0], "key": key, "ask": ask})
		},
	}
	open.Flags().StringVar(&key, "key", "", "the Thread's key (default ask/<id>)")
	open.Flags().StringVar(&ask, "ask", "", "what you want to know")
	threadID.AddCommand(&cobra.Command{
		Use: "show <thread>", Short: "A Thread and its log", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := coreClient()
			if err != nil {
				return err
			}
			var t threadRow
			var log []struct {
				At     time.Time `json:"at"`
				Kind   string    `json:"kind"`
				Ref    string    `json:"ref"`
				Author string    `json:"author"`
				Text   string    `json:"text"`
			}
			ctx, id := cmd.Context(), url.PathEscape(args[0])
			if _, err := c.Do(ctx, http.MethodGet, "/v1/threads/"+id, nil, &t); err != nil {
				return err
			}
			c.Do(ctx, http.MethodGet, "/v1/threads/"+id+"/log", nil, &log)
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "%s  %s  %s\nkey %s · %d findings · last found %s ago\n", t.ID, threadMarks(t.State, t.Seen, t.Work), t.Title, t.Key, t.Findings, age(t.LastSeen))
			if t.Answer != nil {
				fmt.Fprintf(w, "\nAnswer:\n%s\n", *t.Answer)
			}
			for _, e := range log {
				fmt.Fprintf(w, "%s  %-13s %s %s: %s\n", e.At.Local().Format("01-02 15:04"), e.Kind, e.Ref, e.Author, e.Text)
			}
			return nil
		},
	}, &cobra.Command{
		Use: "say <thread> \"<text>\"", Short: "Say something in a Thread; the Mayor's next turn reads it", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return postThread(cmd, "/v1/threads/"+url.PathEscape(args[0])+"/say", map[string]string{"text": args[1]})
		},
	}, &cobra.Command{
		Use: "seen <thread>", Aliases: []string{"close"}, Args: cobra.ExactArgs(1),
		Short: "Mark a Thread seen: out of your inbox until its finding changes or comes back (accepts its answer)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return postThread(cmd, "/v1/threads/"+url.PathEscape(args[0])+"/seen", nil)
		},
	}, &cobra.Command{
		Use: "theme <thread> \"<theme>\"", Args: cobra.ExactArgs(2),
		Short: "File a Thread under a theme yourself (the town never changes it after); \"\" gives it back to the town",
		RunE: func(cmd *cobra.Command, args []string) error {
			return postThread(cmd, "/v1/threads/"+url.PathEscape(args[0])+"/theme", map[string]string{"theme": args[1]})
		},
	}, &cobra.Command{
		Use: "reinvestigate <thread>", Short: "Start a new investigation on a Thread", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct {
				Investigation string
				Queued        bool
			}
			if err := do(cmd, http.MethodPost, "/v1/threads/"+url.PathEscape(args[0])+"/reinvestigate", nil, &out); err != nil {
				return err
			}
			if out.Queued {
				fmt.Fprintf(cmd.OutOrStdout(), "queued: the investigation starts when the core takes it; follow it: pw thread show %s\n", args[0])
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s\nthread %s; follow it: pw work log %s\n", out.Investigation, args[0], out.Investigation)
			return nil
		},
	}, open)
	return threadID
}

func newThemes() *cobra.Command {
	cmd := &cobra.Command{Use: "themes", Short: "The themes open Threads are filed under: sort the unfiled ones, rename one"}
	cmd.AddCommand(&cobra.Command{
		Use: "sort", Short: "File every open Thread without a theme, in one run of the theme agent", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var out struct {
				Workflow string
				Threads  int
			}
			if err := do(cmd, http.MethodPost, "/v1/themes/sort", nil, &out); err != nil {
				return err
			}
			if out.Threads == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "every open Thread has a theme")
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "filing %d Threads (%s); pw now shows them under their themes as they are filed\n", out.Threads, out.Workflow)
			return nil
		},
	}, &cobra.Command{
		Use: "rename \"<theme>\" \"<new name>\"", Short: "Rename a theme on every Thread that has it (the name is then yours)", Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var out struct{ Threads int }
			if err := do(cmd, http.MethodPost, "/v1/themes/rename", map[string]string{"from": args[0], "to": args[1]}, &out); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%d Threads now under %s\n", out.Threads, args[1])
			return nil
		},
	})
	return cmd
}
