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
var parts = []string{"header", "tabs", "inbox", "activity", "calls", "finished", "trends", "knowledge", "roles", "playbooks", "definitions",
	"connections", "health", "config", "docs"}

// still are the parts that do not read the Town Hall snapshot: each reads its own data.
var still = []string{"calls", "knowledge", "roles", "playbooks", "definitions", "connections", "trends", "config", "docs"}

// data is what the templates read.
type data struct {
	H                   client.Hall
	Town, Title, Script string
	Know                client.KnowPage
	Connections         []client.Connection
	Health              client.HealthPage
	Ref                 client.Reference
	Workflows           client.Workflows
	Trends              client.Trends
	Defs                []client.DefRow
	Calls               []client.CallRow
	Runners             []client.Runner
	Doc                 string // the page of the manual that is open
	Full                bool   // the whole page: Health's workflows and failures, and Trends, are read when shown
}

// Conns are the connections in one state: active or revoked.
func (d data) Conns(state string) []client.Connection {
	var out []client.Connection
	for _, c := range d.Connections {
		if c.State == state {
			out = append(out, c)
		}
	}
	return out
}

// Problems are the core's problems of the given severities.
func (d data) Problems(sev ...string) []client.Problem {
	var out []client.Problem
	for _, p := range d.H.Problems {
		if slices.Contains(sev, p.Severity) {
			out = append(out, p)
		}
	}
	return out
}

// Running counts the runs going in the live Works.
func (d data) Running() (n int) {
	for _, w := range d.H.Works {
		n += len(w.Runs)
	}
	return n
}

// headline is a title short enough for one line of a list: the first line, up to its first
// sentence, at most 110 characters.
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

// took is how long something ran, or "" while it has not ended.
func took(from, to time.Time) string {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return ""
	}
	return to.Sub(from).Round(time.Second).String()
}

// hall reads what part needs ("" the whole page): the snapshot, and each tab's own reader.
func (v *View) hall(r *http.Request, part string) (data, error) {
	d := data{Town: v.Name, Script: "townhall.js", Full: part == ""}
	ctx, q := r.Context(), r.URL.Query()
	var err error
	if !slices.Contains(still, part) {
		d.H, err = v.Src.Hall(ctx)
	}
	read := func(parts string, f func() error) {
		if err == nil && (part == "" || strings.Contains(" "+parts+" ", " "+part+" ")) {
			err = f()
		}
	}
	read("connections docs", func() (e error) { d.Connections, e = v.Src.Connections(ctx); return })
	read("health header tabs", func() (e error) { d.Health, e = v.Src.Health(ctx); return })
	read("docs roles playbooks config", func() (e error) { d.Ref, e = v.Src.Reference(ctx); return })
	read("definitions", func() (e error) { d.Defs, e = v.Src.Definitions(ctx); return })
	read("calls", func() (e error) { d.Calls, e = v.Src.Calls(ctx); return })
	read("activity health", func() (e error) { d.Runners, e = v.Src.Runners(ctx); return })
	// Health's workflows and failures, and Trends, cost queries a full page need not pay: each is
	// read when its tab is shown, never on the tick
	if err == nil && part == "health" {
		d.Workflows, err = v.Src.Workflows(ctx)
	}
	if err == nil && part == "trends" {
		d.Trends, err = v.Src.Trends(ctx)
	}
	if d.Doc = q.Get("doc"); v.pages.Lookup("doc-"+d.Doc) == nil {
		d.Doc = "overview"
	}
	read("knowledge", func() (e error) {
		depth, _ := strconv.Atoi(q.Get("depth"))
		d.Know, e = v.Src.KnowledgePage(ctx, q.Get("node"), depth, client.KnowFilter{Q: strings.TrimSpace(q.Get("q")),
			Type: q.Get("type"), Stage: q.Get("stage"), Since: q.Get("since"), About: q.Get("about")})
		return
	})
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

// getWork is a Work's own page: live or finished, its state, runs and story.
func (v *View) getWork(w http.ResponseWriter, r *http.Request) error {
	p, err := v.Src.WorkPage(r.Context(), r.PathValue("id"))
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return v.render(w, "error", map[string]any{"Town": v.Name, "Error": err.Error()})
	}
	return v.render(w, "work", map[string]any{"Town": v.Name, "Title": p.Work.ID, "P": p})
}
