package view

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runes"
)

// parts are the fragments of the page the script fetches on a stream event.
var parts = []string{"header", "tabs", "attention", "agents", "watches", "investigations", "threads", "recent", "knowledge", "roles", "playbooks", "connections", "health", "trends", "config", "docs"}

// still are the parts that do not read the Town Hall snapshot: each reads its own data.
var still = []string{"knowledge", "roles", "playbooks", "connections", "health", "trends", "config", "docs"}

// hallData is the snapshot as the templates read it.
type hallData struct {
	client.TownHall
	Town, Title, Script string
	Know                client.KnowPage
	Connections         []client.Connection
	Health              client.HealthPage
	Ref                 client.Reference
	Workflows           client.Workflows
	Trends              client.Trends
	Doc                 string // the page of the manual that is open
	Full                bool   // the whole page: Health's workflows, queues and failures, and Trends, are read when shown
}

// Conns are the connections in one state: active or revoked.
func (h hallData) Conns(state string) []client.Connection {
	var out []client.Connection
	for _, c := range h.Connections {
		if c.State == state {
			out = append(out, c)
		}
	}
	return out
}

func (h hallData) Severity(sev ...string) []client.Attention {
	var out []client.Attention
	for _, a := range h.Attention {
		if slices.Contains(sev, a.Severity) {
			out = append(out, a)
		}
	}
	return out
}

// Need are the rows that wait on the overseer: "decide" (an approval of the town's, or a direction
// a workflow waits on: a plan, a question, a runner) or "act" (what an answer or a watch asks).
func (h hallData) Need(group string) []client.Attention {
	var out []client.Attention
	for _, a := range h.Severity("blocked") {
		if answered(a.Key) == (group == "act") {
			out = append(out, a)
		}
	}
	return out
}

// Work are the Threads the page lists (live or not yet seen: what the town works on now), or the standing ones.
// Themes is the open Threads that are not standing, grouped by theme (client.Themes).
func (h hallData) Themes() []client.ThemeGroup { return client.Themes(h.Work(false)) }

func (h hallData) Work(standing bool) []client.ThreadRow {
	var out []client.ThreadRow
	for _, t := range h.Threads {
		if t.Standing == standing {
			out = append(out, t)
		}
	}
	return out
}

// headline is a title short enough for one line of a list: the first line, up to its first
// sentence, at most 110 bytes.
func headline(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if i := strings.Index(s, ". "); i > 20 {
		s = s[:i]
	}
	return runes.Cut(s, 110, "…")
}

// lead splits an answer into its first paragraph (its TL;DR, by the Mayor's skill) and the rest. An
// answer whose first paragraph is long has no lead: all of it is the rest.
func lead(s string) (string, string) {
	s = strings.TrimSpace(s)
	l, rest, ok := strings.Cut(s, "\n\n")
	if !ok {
		l, rest, _ = strings.Cut(s, "\n")
	}
	if l = strings.TrimSpace(l); len(l) > 300 {
		return "", s
	}
	return l, strings.TrimSpace(rest)
}

// took is how long a step ran, or "" while it has not ended.
func took(from, to time.Time) string {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return ""
	}
	return to.Sub(from).Round(time.Second).String()
}

// Invs are the investigations of one group: waiting, running or ended.
func (h hallData) Invs(group string) []client.InvRow {
	var out []client.InvRow
	for _, x := range h.Investigations {
		if x.Group == group {
			out = append(out, x)
		}
	}
	return out
}

// hall reads the snapshot, and the Knowledge tab (?node=, ?depth=) when part is knowledge or "".
func (v *View) hall(r *http.Request, part string) (hallData, error) {
	d := hallData{Town: v.Name, Script: "townhall.js"}
	var err error
	if !slices.Contains(still, part) {
		d.TownHall, err = v.Src.TownHall(r.Context())
	}
	if err == nil && (part == "" || part == "connections" || part == "docs") {
		d.Connections, err = v.Src.Connections(r.Context())
	}
	if err == nil && (part == "" || part == "health" || part == "header") {
		d.Health, err = v.Src.Health(r.Context())
	}
	// Health's workflows, queues and failures, and Trends, cost queries a full page need not pay: each is read
	// when its tab is shown, never on the tick
	if err == nil && part == "health" {
		d.Workflows, err = v.Src.Workflows(r.Context())
	}
	if err == nil && part == "trends" {
		d.Trends, err = v.Src.Trends(r.Context())
	}
	d.Full = part == ""
	if d.Doc = r.URL.Query().Get("doc"); v.pages.Lookup("doc-"+d.Doc) == nil {
		d.Doc = "overview"
	}
	if err == nil && (part == "" || part == "docs" || part == "roles" || part == "playbooks" || part == "config") {
		d.Ref, err = v.Src.Reference(r.Context())
	}
	if err == nil && (part == "" || part == "knowledge") {
		depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
		q := r.URL.Query()
		d.Know, err = v.Src.KnowledgePage(r.Context(), q.Get("node"), depth, client.KnowFilter{Q: strings.TrimSpace(q.Get("q")),
			Type: q.Get("type"), Stage: q.Get("stage"), Since: q.Get("since"), About: q.Get("about")})
	}
	return d, err
}

// townHall is the whole page; part is one fragment, from the same templates.
func (v *View) townHall(w http.ResponseWriter, r *http.Request) error {
	d, err := v.hall(r, "")
	if err != nil {
		return err
	}
	return v.render(w, "townhall", d)
}

func (v *View) part(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("part")
	if !slices.Contains(parts, name) {
		http.NotFound(w, r)
		return nil
	}
	d, err := v.hall(r, name)
	if err != nil {
		return err
	}
	return v.render(w, "part-"+name, d)
}

// answered: the row is what an answer or a watch's notice asks of the overseer (approval, merge or
// direction), not something a workflow waits on.
func answered(key string) bool { return strings.HasSuffix(key, ":answer") }

// word is a row's kind as a word: approval, question, plan, … or the problem's id.
func word(key string) string {
	k := strings.TrimPrefix(strings.TrimPrefix(key, "inbox:"), "problem:")
	k, _, _ = strings.Cut(k, ":")
	return k
}

// thread is the Thread page: findings, plans, rounds and steps, results, answer, inbox rows.
func (v *View) getThread(w http.ResponseWriter, r *http.Request) error {
	p, err := v.Src.ThreadPage(r.Context(), r.PathValue("id"))
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return v.render(w, "error", map[string]any{"Town": v.Name, "Error": err.Error()})
	}
	return v.render(w, "thread", map[string]any{"Town": v.Name, "Title": p.Thread.ID, "P": p})
}
