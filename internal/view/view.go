package view

// The page's server side: read-only, served on 127.0.0.1 to the link pw up and pw now print (its
// key becomes a cookie; no login step). Every page is a GET rendered with html/template under a
// strict CSP; nothing on a page submits; a request with no key, under another host name or from
// another origin is refused.

import (
	"context"
	"crypto/subtle"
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
	"github.com/asitha-w/pw-town/internal/runes"
)

//go:embed templates static
var files embed.FS

// Source is what the pages read: the core's own readers, in process.
type Source interface {
	Hall(context.Context) (client.Hall, error)
	WorkPage(context.Context, string) (client.WorkPage, error)
	KnowledgePage(ctx context.Context, node string, depth int, f client.KnowFilter) (client.KnowPage, error)
	Connections(context.Context) ([]client.Connection, error)
	Health(context.Context) (client.HealthPage, error)
	Reference(context.Context) (client.Reference, error)
	Workflows(context.Context) (client.Workflows, error)
	Trends(context.Context) (client.Trends, error)
	Definitions(context.Context) ([]client.DefRow, error)
	Calls(context.Context) ([]client.CallRow, error)
	Runners(context.Context) ([]client.Runner, error)
}

// View serves the page.
type View struct {
	Src   Source
	Name  string // the town's name, for titles
	Key   string // the page's key (town.PageKey): only a request holding it reads the page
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

// Admits reports whether r reads as the page: Local, and holding the page's key (Key, the link pw up
// and pw now print) in its cookie. The Host name alone proves nothing: a container on the town's
// network reaches the core and can send any.
func (v *View) Admits(r *http.Request) bool {
	c, err := r.Cookie(v.cookie())
	return Local(r) && v.Key != "" && err == nil && subtle.ConstantTimeCompare([]byte(c.Value), []byte(v.Key)) == 1
}

func (v *View) cookie() string { return "pw_page_" + v.Key[:min(8, len(v.Key))] }

// Local reports whether r may read as the page: a GET under one of this machine's names, with no
// Origin or this page's own (the port is bound to 127.0.0.1).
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
	m.HandleFunc("GET /work/{id}", v.page(v.getWork))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secure(w)
		key := r.URL.Query().Get("key")
		switch {
		case !LocalHost(r):
			http.Error(w, "the page answers on 127.0.0.1 only", http.StatusMisdirectedRequest)
		case r.Method != http.MethodGet && r.Method != http.MethodHead:
			http.Error(w, "the page is read-only", http.StatusMethodNotAllowed)
		case key != "" && v.Key != "" && subtle.ConstantTimeCompare([]byte(key), []byte(v.Key)) == 1:
			// the link: its key becomes a cookie the page's own requests carry, and leaves the address
			http.SetCookie(w, &http.Cookie{Name: v.cookie(), Value: v.Key, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			q := r.URL.Query()
			q.Del("key")
			http.Redirect(w, r, (&url.URL{Path: r.URL.Path, RawQuery: q.Encode()}).String(), http.StatusSeeOther)
		case !v.Admits(r):
			http.Error(w, "open the town's page from the link pw now prints: it holds the page's key", http.StatusUnauthorized)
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
var docTitles = map[string]string{"overview": "How the town works", "parts": "What it is made of", "storage": "Data storage shape", "tables": "The five tables", "ids": "Ids",
	"work": "How a Work lives", "waits": "How a wait works", "runs": "Runs and agents", "roles": "Roles and playbooks", "watches": "Watches and jobs",
	"record": "The record", "connections": "Connections and agreements", "health": "Health and the Doctor", "knowledge": "Knowledge",
	"settings": "Settings and limits", "cli": "The pw commands", "glossary": "Glossary"}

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
	"headline": headline,
	"lead":     func(s string) string { l, _ := lead(s); return l },
	"rest":     func(s string) string { _, r := lead(s); return r },
	"took":     took,
	"add":      func(a, b int) int { return a + b },
	"ms": func(ms int64) string {
		return (time.Duration(ms) * time.Millisecond).Round(time.Millisecond * 100).String()
	},
	"join":       strings.Join,
	"day":        func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
	"ago":        func(t time.Time) string { return time.Since(t).Round(time.Second).String() },
	"follow":     func(f client.Follow) string { return f.Words(time.Now()) },
	"iso":        func(t time.Time) string { return t.UTC().Format(time.RFC3339) },
	"clock":      func(t time.Time) string { return t.Local().Format("15:04:05") },
	"rawq":       func(s string) template.URL { return template.URL(s) }, // a query the server encoded
	"list":       func(s ...string) []string { return s },
	"trimPrefix": func(s, p string) string { return strings.TrimPrefix(s, p) },
	"hasprefix":  strings.HasPrefix,
	// splitg is a group of the manual's tree, "Title|page page": its title, then its pages
	"splitg": func(g string) []string {
		t, pages, _ := strings.Cut(g, "|")
		return append([]string{t}, strings.Fields(pages)...)
	},
	"doctitle": func(page string) string { return docTitles[page] },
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
	"cut": func(n int, s string) string { return runes.Cut(s, n, "…") },
}
