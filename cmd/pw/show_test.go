package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/asitha-w/pw-town/assets"
	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/town"
)

// townAPI is a fake core: each path's answer as JSON, the requests it was asked ("POST /v1/defs")
// and the bodies sent with them.
type townAPI struct {
	bodies map[string]any
	asked  []string
	sent   map[string]string
}

func (a *townAPI) serve(w http.ResponseWriter, r *http.Request) {
	a.asked = append(a.asked, r.Method+" "+r.URL.Path)
	b, _ := io.ReadAll(r.Body)
	if a.sent == nil {
		a.sent = map[string]string{}
	}
	a.sent[r.Method+" "+r.URL.Path] = string(b)
	v, ok := a.bodies[r.URL.Path]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte(`{"error": "no such thing"}`))
		return
	}
	json.NewEncoder(w).Encode(v)
}

func ref(id, kind, r string) client.IDRef { return client.IDRef{ID: id, Kind: kind, Ref: r} }

// fakeTown answers for one thing of each kind: work-7, run-12, watch-3 (disk), job-1 (budget, and a
// watch of that name too), role-2 (investigator), item-4, connection-3 and record-812.
func fakeTown() *townAPI {
	at := time.Date(2026, 3, 1, 10, 0, 0, 0, time.Local)
	h := hall()
	h.Schedules = []client.Schedule{{ID: "watch-3", Name: "disk", Kind: "watch", Every: "1h", State: "active", Last: &at, LiveWorks: 2,
		LastError: "kubectl: no context"}}
	h.Inbox = append(h.Inbox, client.Item{Wait: client.Wait{Item: "item-9", Work: "proposal:watch/disk@2", Question: "Approve the watch disk?",
		Options: []string{"approve", "reject"}}})
	page := client.WorkPage{Work: client.WorkRow{ID: "work-7", Ref: "work_a1", Title: "The shop is slow", Goal: "find why"}, Pruned: true, Node: "work/work-7",
		Record: &client.Finished{Outcome: "answered", At: at},
		Runs:   []client.RunRow{{ID: "run-12", Step: "logs", Profile: "deep", Status: "done", Found: "the config map", Given: &client.Given{Kind: "worker", Prompt: "Look at the logs"}}},
		Story: []client.StoryLine{{At: at, What: "start", Ref: "work-7", Text: "ask: The shop is slow"}, {At: at.Add(time.Minute), What: "asked", Ref: "item-4", Text: "May I restart?"},
			{At: at.Add(2 * time.Minute), What: "replied", Text: "yes"}, {At: at.Add(3 * time.Minute), What: "finished", Ref: "record-9", Text: "answered after 2 rounds", USD: 1.5}}}
	return &townAPI{bodies: map[string]any{
		"/v1/id/work-7": ref("work-7", "work", "work_a1"), "/v1/work/work_a1": page,
		"/v1/id/run-12": ref("run-12", "run", "work_a1.A.1"), "/v1/runs/run-12": client.RunPage{Work: "work-7", Run: client.RunRow{ID: "run-12", Step: "logs",
			Profile: "deep", Status: "done", Outcome: "result", CostUSD: 0.4, Found: "the config map changed", Steps: []client.RunStep{{ID: 1, Name: "claude", Ms: 900}},
			Calls: []client.CallRow{{ID: "record-30", Connection: "kube", Command: "kubectl get cm"}}, Given: &client.Given{Kind: "worker", Model: "sonnet", Prompt: "Look at the logs"}}},
		"/v1/id/watch-3": ref("watch-3", "watch", "disk"), "/v1/id/job-1": ref("job-1", "job", "budget"),
		"/v1/defs/watch/disk": map[string]any{"versions": []defRow{{ID: "watch-3", Kind: "watch", Name: "disk", Version: 2, State: "proposed", Body: "#!/bin/sh\necho two",
			Trial: json.RawMessage(`{"ok": true, "findings": 0}`)}, {ID: "watch-3", Kind: "watch", Name: "disk", Version: 1, State: "active", Body: "#!/bin/sh\necho one"}}},
		"/v1/defs/job/budget":      map[string]any{"versions": []defRow{{ID: "job-1", Kind: "job", Name: "budget", Version: 1, State: "active", Body: "# pw-job: budget\nspend"}}},
		"/v1/defs/watch/disk/runs": []client.WatchRun{{ID: "record-40", Kind: "tick", At: at, Version: 1, Outcome: "failed", Error: "kubectl: no context"}},
		"/v1/townhall":             h,
		"/v1/defs": []defRow{{ID: "watch-3", Kind: "watch", Name: "disk", Version: 1, State: "active"}, {ID: "job-1", Kind: "job", Name: "budget", Version: 1, State: "active"},
			{ID: "watch-5", Kind: "watch", Name: "budget", Version: 1, State: "paused"}, {ID: "role-2", Kind: "role", Name: "investigator", Version: 3, State: "active", Doc: town.Role{About: "looks into a problem"}}},
		"/v1/id/role-2":       ref("role-2", "role", "investigator"),
		"/v1/roles":           []town.Role{{Name: "investigator", Version: 3, Short: "role-2", About: "looks into a problem", Connections: []string{"kube"}, Body: "Read the logs first."}},
		"/v1/id/item-4":       ref("item-4", "item", "work_a1"),
		"/v1/id/connection-3": ref("connection-3", "connection", "kube"),
		"/v1/connections": []client.Connection{{ID: "connection-1", Name: "kube", State: "revoked", Agreement: "old"},
			{ID: "connection-3", Name: "kube", Tool: "kubectl", Target: "kind-x", State: "active", Agreement: "read only", Never: []string{"kubectl delete"}, Changes: "none", Calls7d: 12, Refused7d: 1, Runner: "local"}},
		"/v1/runners": []client.Runner{{Name: "local", Where: "local", Serves: []string{"watches", "calls"}, Holds: []string{"kube"}, State: "active", Seen: &at},
			{Name: "ops", Where: "remote", Serves: []string{"calls"}, Holds: []string{"prod"}, State: "active", Waiting: 2}},
		"/v1/levels": []client.Level{{Playbook: "playbook/disk-full", Title: "A disk fills", Version: "0a1b2c3d4e5f", Level: "propose", Reviewed: true,
			Good: 1, Need: 3, Why: "reviewed 2026-03-01 10:00Z; 1 good of 3 needed for finish since the version began (no miss)"}},
		"/v1/records/record-812": client.Record{ID: "record-812", At: at, Kind: "call", Name: "session", Run: "run-12", Labels: json.RawMessage(`{"tool": "kubectl"}`),
			Measures: json.RawMessage(`{}`), Body: json.RawMessage(`{"argv": ["get", "pods"]}`)},
		"/v1/work":                  []client.Work{{ID: "work-7", Source: "ask", Title: "The shop is slow", StartedAt: at}},
		"/v1/inbox":                 []client.Wait{{Item: "item-5", Work: "proposal:watch/disk@1"}, {Item: "item-6", Work: "proposal:job/budget@1"}},
		"/v1/defs/watch/disk/pause": defRow{Name: "disk", Version: 1, State: "paused"}, "/v1/defs/watch/disk/resume": defRow{Name: "disk", Version: 1, State: "active"},
		"/v1/defs/job/budget/fire": map[string]string{"run": "run-40"}, "/v1/roles/investigator": map[string]string{},
	}}
}

// pw show reads each kind of id from its routes; a name works where one definition has it; an
// unknown id and a name two definitions share are errors.
func TestShow(t *testing.T) {
	for _, c := range []struct {
		args  []string
		asked string
		want  []string
	}{
		{[]string{"work-7"}, "GET /v1/id/work-7,GET /v1/work/work_a1", []string{"work-7 · work_a1 · ", "finished 2026-03-01 10:00 · answered", "goal:\n  find why",
			"run run-12 · step logs (deep) · done", "  found: the config map", "Story\n2026-03-01 10:00  start    work-7 ask: The shop is slow\n2026-03-01 10:01  asked    item-4 May I restart?\n" +
				"2026-03-01 10:02  replied  yes\n2026-03-01 10:03  finished record-9 answered after 2 rounds · $1.50\n", "DBOS no longer keeps", "pw know describe work/work-7"}},
		{[]string{"work-7", "--given"}, "", []string{"  given: worker on  · ", "  Look at the logs"}},
		{[]string{"run-12"}, "GET /v1/id/run-12,GET /v1/runs/run-12", []string{"run-12 · a run of work-7 · step logs (deep) · done result · $0.40", "found:\n  the config map changed",
			"step 1 claude · 900ms", "call record-30 · kube · exit 0 · kubectl get cm", "given: worker on sonnet", "Look at the logs"}},
		{[]string{"watch-3"}, "GET /v1/id/watch-3,GET /v1/defs/watch/disk,GET /v1/townhall,GET /v1/defs/watch/disk/runs", []string{"watch-3 · watch disk",
			"active · every 1h · last 2026-03-01 10:00", "2 live Works", "last error: kubectl: no context", "v2   proposed", "-- v2 (proposed) --\n#!/bin/sh\necho two",
			"-- trial: ok, nothing found", "approval waits: pw reply item-9 approve (or reject)", "-- v1 (active) --", "record-40 · tick v1 · failed", "  error: kubectl: no context"}},
		{[]string{"job-1"}, "GET /v1/id/job-1,GET /v1/defs/job/budget,GET /v1/townhall", []string{"job-1 · job budget", "-- v1 (active) --\n# pw-job: budget\nspend"}},
		{[]string{"role-2"}, "GET /v1/id/role-2,GET /v1/roles", []string{"# pw-role: investigator\n# about: looks into a problem\n# connections: kube\nRead the logs first.\n"}},
		{[]string{"item-4"}, "GET /v1/id/item-4,GET /v1/townhall", []string{"item-4 · work-7 · ", "question:\n  May I restart\n  the shop?", "options: yes | no", "  pw reply item-4 yes"}},
		{[]string{"connection-3"}, "GET /v1/id/connection-3,GET /v1/connections", []string{"connection-3 · active · kube · kubectl · kind-x", ": read only",
			"never: kubectl delete", "changes: none (read only: every change is refused)", "commands: 12 in 7 days, 1 refused"}},
		{[]string{"playbook/disk-full"}, "GET /v1/levels", []string{"playbook/disk-full · A disk fills\nlevel: propose · version 0a1b2c3d4e5f",
			"good runs since the last miss: 1 of 3 for finish · misses: 0, the last never"}},
		{[]string{"record-812"}, "GET /v1/records/record-812", []string{"record-812 · call session", "work - · run run-12", "labels:\n  {\n    \"tool\": \"kubectl\"", "body:\n  {\n    \"argv\""}},
		{[]string{"disk"}, "GET /v1/defs,GET /v1/defs/watch/disk,GET /v1/townhall,GET /v1/defs/watch/disk/runs", []string{"watch-3 · watch disk"}},
		{[]string{"investigator"}, "GET /v1/defs,GET /v1/roles", []string{"# pw-role: investigator"}},
	} {
		api := fakeTown()
		out, err := runPw(t, api.serve, append([]string{"show"}, c.args...)...)
		if err != nil {
			t.Errorf("pw show %v: %v\n%s", c.args, err, out)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("pw show %v lacks %q:\n%s", c.args, w, out)
			}
		}
		if c.asked != "" && strings.Join(api.asked, ",") != c.asked {
			t.Errorf("pw show %v asked %v, want %s", c.args, api.asked, c.asked)
		}
	}
	for _, c := range []struct{ arg, want string }{{"work-99", "no such id: work-99"}, {"budget", "budget names job-1 and watch-5: give the id"},
		{"nobody", "nothing is named nobody"}} {
		if _, err := runPw(t, fakeTown().serve, "show", c.arg); err == nil || exitCode(err) != ExitError || !strings.Contains(err.Error(), c.want) {
			t.Errorf("pw show %s: %v, want exit 1 with %q", c.arg, err, c.want)
		}
	}
}

// pw list: every kind, grouped, or one kind with no heading; the revoked connections only with --all.
func TestList(t *testing.T) {
	api := fakeTown()
	out, err := runPw(t, api.serve, "list")
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"Watches\nwatch-3        disk                     v1   active\nwatch-5        budget                   v1   paused\n",
		"\nJobs\njob-1          budget                   v1   active\n", "\nRoles\nrole-2         investigator             v3   active · looks into a problem\n",
		"\nLive Works\nwork-7         ask · ", "               The shop is slow\n", "\nConnections\nconnection-3   active   kind-x · kube · kubectl · changes none · 12 commands, 1 stopped in 7 days · held by local\n",
		"\nRunners\nlocal          local   seen ", " · serves watches, calls · holds kube\nops            remote  never seen · serves calls · holds prod · 2 calls waiting for it\n",
		"\nPlaybooks, at the level each has earned\nplaybook/disk-full             propose  A disk fills\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("pw list lacks %q:\n%s", w, out)
		}
	}
	if strings.Contains(out, "connection-1") || strings.Join(api.asked, ",") != "GET /v1/defs,GET /v1/work,GET /v1/connections,GET /v1/levels,GET /v1/runners" {
		t.Errorf("pw list: a revoked connection, or asked %v", api.asked)
	}
	api = fakeTown()
	out, err = runPw(t, api.serve, "list", "job")
	if err != nil || out != "job-1          budget                   v1   active\n" || strings.Join(api.asked, ",") != "GET /v1/defs" {
		t.Errorf("pw list job: %q %v %v", out, err, api.asked)
	}
	if out, _ := runPw(t, fakeTown().serve, "list", "connection", "--all"); !strings.Contains(out, "connection-1") {
		t.Errorf("pw list connection --all:\n%s", out)
	}
	if _, err := runPw(t, fakeTown().serve, "list", "thread"); err == nil {
		t.Error("pw list thread did not fail")
	}
}

// pw define reads the kind from the file: a watch is proposed and tried, and the reply that
// approves it is printed; a job is proposed; a role is set.
func TestDefine(t *testing.T) {
	dir := t.TempDir()
	file := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte(body), 0o644)
		return p
	}
	for _, c := range []struct {
		file, asked, kind string
		want              []string
	}{
		{file("disk.sh", "#!/bin/sh\n# pw-watch: disk\n# every: 1h\necho\n"), "POST /v1/defs,POST /v1/defs/watch/disk/trial,GET /v1/inbox", "watch",
			[]string{"proposed watch-3 (watch disk) v1\ntrying it once...\nok, nothing found", "approval asked: pw reply item-5 approve (or reject)\n"}},
		{file("budget.job", "# pw-job: budget\n# every: 6h\n# role: investigator\nspend\n"), "POST /v1/defs,GET /v1/inbox", "job",
			[]string{"proposed job-1 (job budget) v1\napproval asked: pw reply item-6 approve (or reject)\n"}},
		{file("investigator.md", "# about: looks into a problem\n# pw-role: investigator\nRead the logs first.\n"), "PUT /v1/roles", "",
			[]string{"role-2 (role investigator) is at version 3: the next step with this role reads it\n"}},
	} {
		api := fakeTown()
		var d defRow
		switch c.kind {
		case "watch":
			d = defRow{ID: "watch-3", Kind: "watch", Name: "disk", Version: 1}
			api.bodies["/v1/defs/watch/disk/trial"] = map[string]any{"done": true, "def": defRow{Trial: json.RawMessage(`{"ok": true}`)}}
		case "job":
			d = defRow{ID: "job-1", Kind: "job", Name: "budget", Version: 1}
		}
		api.bodies["/v1/defs"] = d
		out, err := runPw(t, api.serve, "define", c.file)
		if err != nil || strings.Join(api.asked, ",") != c.asked {
			t.Errorf("pw define %s: %v, asked %v\n%s", c.file, err, api.asked, out)
		}
		for _, w := range c.want {
			if !strings.Contains(out, w) {
				t.Errorf("pw define %s lacks %q:\n%s", c.file, w, out)
			}
		}
		if c.kind != "" && !strings.Contains(api.sent["POST /v1/defs"], `"kind":"`+c.kind+`"`) {
			t.Errorf("pw define %s sent %s", c.file, api.sent["POST /v1/defs"])
		}
	}
	if _, err := runPw(t, fakeTown().serve, "define", file("notes.txt", "hello\n")); err == nil || !strings.Contains(err.Error(), "is not a watch") {
		t.Errorf("pw define of a file of no kind: %v", err)
	}
}

// pause, resume and fire take a watch's or a job's id, retire a role's; each calls its route.
func TestDefVerbs(t *testing.T) {
	for _, c := range []struct {
		args       []string
		asked, out string
	}{
		{[]string{"pause", "watch-3", "--reason", "noisy"}, "GET /v1/id/watch-3,POST /v1/defs/watch/disk/pause", "watch-3 (watch disk) v1: paused\n"},
		{[]string{"resume", "watch-3"}, "GET /v1/id/watch-3,POST /v1/defs/watch/disk/resume", "watch-3 (watch disk) v1: active\n"},
		{[]string{"fire", "job-1"}, "GET /v1/id/job-1,POST /v1/defs/job/budget/fire", "fired job-1 (job budget): run run-40\n"},
		{[]string{"retire", "role-2"}, "GET /v1/id/role-2,DELETE /v1/roles/investigator", "role-2 (role investigator): retired: no new step may name it\n"},
	} {
		api := fakeTown()
		out, err := runPw(t, api.serve, c.args...)
		if err != nil || out != c.out || strings.Join(api.asked, ",") != c.asked {
			t.Errorf("pw %v: %q %v, asked %v", c.args, out, err, api.asked)
		}
		if c.args[0] == "pause" && api.sent["POST /v1/defs/watch/disk/pause"] != `{"reason":"noisy"}` {
			t.Errorf("pause sent %q", api.sent["POST /v1/defs/watch/disk/pause"])
		}
	}
	if _, err := runPw(t, fakeTown().serve, "pause", "role-2"); err == nil || !strings.Contains(err.Error(), "role-2 is a role; this takes a watch or a job") {
		t.Errorf("pause of a role: %v", err)
	}
}

// removed names the commands v2 took away: none of them may come back, as a command or an alias.
var removed = []string{"status", "view", "id", "work", "watch", "job", "role", "try", "connection list", "runner restart", "config restart",
	"approve", "reject", "propose", "trial", "given", "log", "runs"}

// The command tree has none of the removed commands; the town's own processes are hidden.
func TestRemovedCommandsAreGone(t *testing.T) {
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, sub := range c.Commands() {
			for _, name := range append([]string{sub.Name()}, sub.Aliases...) {
				if p := strings.TrimSpace(path + " " + name); slices.Contains(removed, p) || slices.Contains(removed, name) && path == "" {
					t.Errorf("pw %s exists", p)
				}
			}
			walk(sub, strings.TrimSpace(path+" "+sub.Name()))
		}
	}
	root := newRoot()
	walk(root, "")
	for _, name := range []string{"core", "runner", "question", "result", "guard-bash"} {
		if c, _, err := root.Find([]string{name}); err != nil || c.Name() != name || !c.Hidden {
			t.Errorf("pw %s: missing or shown in help", name)
		}
	}
}

// visible is every command pw --help shows, as "define", "config apply", ... (help and completion are cobra's).
func visible(c *cobra.Command, path string) []string {
	var out []string
	for _, sub := range c.Commands() {
		if sub.Hidden || sub.Name() == "help" || sub.Name() == "completion" {
			continue
		}
		p := strings.TrimSpace(path + " " + sub.Name())
		out = append(append(out, p), visible(sub, p)...)
	}
	return out
}

var named = regexp.MustCompile(`(?:^|[^/\w-])pw ([a-z][a-z-]*)(?: ([a-z][a-z-]+))?`)

// The docs page's "pw commands" (doc-cli) names every visible command, and every command it names exists;
// the /pw skill names only commands that exist.
func TestDocsNameEveryCommand(t *testing.T) {
	root := newRoot()
	exists := func(m []string) bool {
		c, rest, err := root.Find(slices.DeleteFunc(slices.Clone(m[1:]), func(s string) bool { return s == "" }))
		return err == nil && c != root && (len(rest) == 0 || !c.HasSubCommands())
	}
	b, err := os.ReadFile("../../internal/view/templates/docs.html")
	if err != nil {
		t.Fatal(err)
	}
	docs := string(b)
	i := strings.Index(docs, `{{define "doc-cli"}}`)
	j := strings.Index(docs[i+1:], `{{define `)
	if i < 0 || j < 0 {
		t.Fatal(`docs.html has no page "doc-cli"`)
	}
	section := docs[i : i+1+j]
	for _, p := range visible(root, "") {
		if !strings.Contains(section, "pw "+p+"<") && !strings.Contains(section, "pw "+p+" ") {
			t.Errorf("docs.html's pw commands does not name pw %s", p)
		}
	}
	skill, _ := assets.FS.ReadFile("skills/pw/SKILL.md")
	for name, text := range map[string]string{"docs.html": docs, "the /pw skill": string(skill)} {
		for _, m := range named.FindAllStringSubmatch(text, -1) {
			if !exists(m) {
				t.Errorf("%s names %q, which is no command", name, strings.TrimSpace(m[0]))
			}
		}
	}
}
