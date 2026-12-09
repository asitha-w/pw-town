package view

// The page's server side: read-only, served on 127.0.0.1 with no login. Every page is a GET
// rendered with html/template under a strict CSP; nothing on a page submits; a request under
// another host name or from another origin is refused.

import (
	"context"
	"embed"
	"html/template"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

//go:embed templates static
var files embed.FS

// Source is what the pages read: the core's own snapshot and Thread, in process.
type Source interface {
	TownHall(context.Context) (client.TownHall, error)
	ThreadPage(context.Context, string) (client.ThreadPage, error)
	KnowledgePage(ctx context.Context, node string, depth int, f client.KnowFilter) (client.KnowPage, error)
	Connections(context.Context) ([]client.Connection, error)
	Health(context.Context) (client.HealthPage, error)
	Reference(context.Context) (client.Reference, error)
	Workflows(context.Context) (client.Workflows, error)
	Trends(context.Context) (client.Trends, error)
}

// View serves the page.
type View struct {
	Src   Source
	Name  string // the town's name, for titles
	pages *template.Template
}

// New makes the page over src.
func New(src Source, name string) *View {
	var t *template.Template
	// doc renders one page of the manual (templates/docs.html) by its name
	t = template.Must(template.New("").Funcs(funcs).Funcs(template.FuncMap{"doc": func(page string, d any) (template.HTML, error) {
		var b strings.Builder
		err := t.ExecuteTemplate(&b, "doc-"+page, d)
		return template.HTML(b.String()), err
	}}).ParseFS(files, "templates/*.html"))
	return &View{Src: src, Name: name, pages: t}
}

// Local reports whether r may read as the page: a GET from this machine, under one of its names,
// with no Origin or this page's own (the page has no login; the port is bound to 127.0.0.1).
func Local(r *http.Request) bool {
	if !LocalHost(r) || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host && (u.Scheme == "http" || u.Scheme == "https")
}

// LocalHost: the page answers only to the names of this machine (no DNS rebinding).
func LocalHost(r *http.Request) bool {
	h, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		h = r.Host
	}
	return h == "127.0.0.1" || h == "localhost" || h == "[::1]" || h == "::1"
}

// secure sets the headers every response of the page carries.
func secure(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; "+
		"object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
}

// Handler serves the page; every path not under /v1 or /health comes here.
func (v *View) Handler() http.Handler {
	m := http.NewServeMux()
	static, _ := fs.Sub(files, "static")
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	m.HandleFunc("GET /{$}", v.page(v.townHall))
	m.HandleFunc("GET /townhall/part/{part}", v.page(v.part))
	m.HandleFunc("GET /threads/{id}", v.page(v.getThread))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		switch {
		case !LocalHost(r):
			http.Error(w, "the page answers on 127.0.0.1 only", http.StatusMisdirectedRequest)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			http.Error(w, "the page is read-only", http.StatusMethodNotAllowed)
		default:
			m.ServeHTTP(w, r)
		}
	})
}

// page renders a page, or the error page when the core could not build it.
func (v *View) page(h func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			v.render(w, "error", map[string]any{"Town": v.Name, "Error": err.Error()})
		}
	}
}

func (v *View) render(w http.ResponseWriter, name string, data any) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	return v.pages.ExecuteTemplate(w, name, data)
}

// docTitles names each page of the manual (templates/docs.html, "doc-<page>") in its tree.
var docTitles = map[string]string{"overview": "How the town works", "parts": "What it is made of", "workflows": "How work runs", "durable": "Durable work: what DBOS gives and costs", "settings": "Settings and limits",
	"threads": "Threads", "investigations": "Investigations", "agents": "Agents", "roles": "Roles", "inbox": "The inbox and approvals",
	"watches": "Watches", "commands": "Commands and the record", "connections": "Connections and agreements", "health": "Health and the Doctor", "graph": "The knowledge graph",
	"search": "Search, local first", "playbooks": "Playbooks", "compaction": "Compaction", "glossary": "Glossary", "ids": "Ids", "database": "The database",
	"cli": "The pw commands"}

// reLink finds what the page links in untrusted text: an http(s) URL, or a GitHub reference
// owner/repo#123 (its submatch) that does not continue a word, a path or a URL.
var reLink = regexp.MustCompile(`https?://[^\s<>"'\x60]+|(?:^|[^\w/.#-])([A-Za-z0-9][A-Za-z0-9-]*/[\w.-]+#[0-9]+)\b`)

// links is s as HTML: all of it escaped, each http or https URL and each GitHub reference
// owner/repo#123 (to its issue, which GitHub sends on to a pull request of that number) a link that
// opens in a new tab. s was written by an agent or an outside system: nothing else of it becomes
// HTML, and no other scheme becomes a link.
func links(s string) template.HTML {
	var b strings.Builder
	last := 0
	for _, m := range reLink.FindAllStringSubmatchIndex(s, -1) {
		start, end := m[0], m[1]
		var href string
		if m[2] >= 0 { // a reference: the match may start with the character before it
			start, end = m[2], m[3]
			repo, n, _ := strings.Cut(s[start:end], "#")
			href = "https://github.com/" + repo + "/issues/" + n
		} else {
			end = start + len(strings.TrimRight(s[start:end], ".,;:!?)]}"))
			if u, err := url.Parse(s[start:end]); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
				continue // left as text
			}
			href = s[start:end]
		}
		b.WriteString(template.HTMLEscapeString(s[last:start]))
		b.WriteString(`<a href="` + template.HTMLEscapeString(href) + `" target="_blank" rel="noopener noreferrer">` + template.HTMLEscapeString(s[start:end]) + `</a>`)
		last = end
	}
	b.WriteString(template.HTMLEscapeString(s[last:]))
	return template.HTML(b.String())
}

var funcs = template.FuncMap{
	"links":    links,
	"upper":    strings.ToUpper,
	"headline": headline,
	"lead":     func(s string) string { l, _ := lead(s); return l },
	"rest":     func(s string) string { _, r := lead(s); return r },
	"took":     took,
	"stepsDone": func(steps []client.InvStep) (n int) {
		for _, st := range steps {
			if st.State == "done" || st.State == "skipped" {
				n++
			}
		}
		return n
	},
	"add": func(a, b int) int { return a + b },
	"ms": func(ms int64) string {
		return (time.Duration(ms) * time.Millisecond).Round(time.Millisecond * 100).String()
	},
	"join":       strings.Join,
	"slug":       func(s string) string { return strings.ReplaceAll(s, " ", "-") },
	"day":        func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	"word":       word,
	"answered":   answered,
	"ago":        func(t time.Time) string { return time.Since(t).Round(time.Second).String() },
	"iso":        func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"clock":      func(t time.Time) string { return t.Local().Format("15:04:05") },
	"rawq":       func(s string) template.URL { return template.URL(s) }, // a query the server encoded
	"list":       func(s ...string) []string { return s },
	"trimPrefix": func(s, p string) string { return strings.TrimPrefix(s, p) },
	"hasPrefix":  strings.HasPrefix,
	"split":      strings.Split,
	"doctitle":   func(page string) string { return docTitles[page] },
	// setq is the Knowledge tab's link with one part of the filter changed
	"setq": func(f client.KnowFilter, k, v string) template.URL {
		switch k {
		case "type":
			f.Type = v
		case "stage":
			f.Stage = v
		case "since":
			f.Since = v
		case "about":
			f.About = v
		}
		return template.URL("/?" + strings.TrimPrefix(f.Query(), "&") + "#knowledge")
	},
	"spend": func(today, limit float64) string {
		switch {
		case limit > 0 && today >= limit:
			return "over"
		case limit > 0 && today >= 0.8*limit:
			return "warn"
		}
		return ""
	},
	"cut": func(n int, s string) string {
		if len(s) > n {
			return s[:n] + "…"
		}
		return s
	},
}
