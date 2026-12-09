package view

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// The hostile-text harness: every string the pages show is set to one of these, and no page may
// carry one unescaped.
var hostiles = []string{`<script>alert(1)</script>`, `"><img src=x onerror=alert(2)>`, `javascript:alert(3)`}

// fillHostile sets every string in v (structs, slices, pointers, recursively) to a hostile string,
// and every empty slice to one element, so each template branch that lists rows renders one.
func fillHostile(v reflect.Value, n *int) {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		fillHostile(v.Elem(), n)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Now().Add(-time.Minute)))
			return
		}
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillHostile(v.Field(i), n)
			}
		}
	case reflect.Slice:
		if v.Len() == 0 {
			v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		}
		for i := range v.Len() {
			fillHostile(v.Index(i), n)
		}
	case reflect.String:
		v.SetString(hostiles[*n%len(hostiles)])
		*n++
	case reflect.Interface: // a node's field value
		v.Set(reflect.ValueOf(hostiles[*n%len(hostiles)]))
		*n++
	case reflect.Map: // one hostile key with a hostile value
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillHostile(k, n)
		fillHostile(e, n)
		m := reflect.MakeMap(v.Type())
		m.SetMapIndex(k, e)
		v.Set(m)
	}
}

// checkPage is the harness's assertion: nothing hostile unescaped, the escaped form present (the
// text was shown, not dropped), nothing that submits, nothing loaded from outside the core.
func checkPage(t *testing.T, name, body string) {
	t.Helper()
	for _, h := range hostiles[:2] {
		if strings.Contains(body, h) {
			t.Errorf("%s: unescaped %q", name, h)
		}
	}
	if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("%s: the hostile text is not shown escaped", name)
	}
	if regexp.MustCompile(`(?i)href="javascript:|src="javascript:`).MatchString(body) {
		t.Errorf("%s: a javascript: URL in an attribute", name)
	}
	// html/template quotes every attribute and escapes quotes in text, so with quoted values
	// removed, what remains of each tag is its names
	bare := regexp.MustCompile(`"[^"]*"`).ReplaceAllString(body, `""`)
	if m := regexp.MustCompile(`(?i)<script>|<script[^>]*>[^<]|<[^>]+\son[a-z]+=`).FindString(bare); m != "" {
		t.Errorf("%s: inline script or handler: %s", name, m)
	}
	// the page renders nothing that submits: it is view-only
	if regexp.MustCompile(`(?i)<form|<input|<textarea|<select`).MatchString(body) {
		t.Errorf("%s: an element that submits", name)
	}
	for _, b := range regexp.MustCompile(`(?i)<button[^>]*>`).FindAllString(body, -1) {
		if !strings.Contains(b, `class="copy"`) {
			t.Errorf("%s: a button other than copy: %s", name, b)
		}
	}
	for _, u := range regexp.MustCompile(`(?i)(?:src|href|action)="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		local := strings.HasPrefix(u[1], "/") || strings.HasPrefix(u[1], "#") || strings.HasPrefix(u[1], "?") // this core, this page
		if !local || strings.HasPrefix(u[1], "//") {
			t.Errorf("%s: a URL outside the core: %q", name, u[1])
		}
	}
}

type fakeSource struct {
	th    client.TownHall
	tp    client.ThreadPage
	kp    client.KnowPage
	cs    []client.Connection
	hp    client.HealthPage
	ref   client.Reference
	calls map[string]int // reads of the tabs read only when shown, when set
}

func (f fakeSource) KnowledgePage(context.Context, string, int, client.KnowFilter) (client.KnowPage, error) {
	return f.kp, nil
}

func (f fakeSource) TownHall(context.Context) (client.TownHall, error) {
	if f.calls != nil {
		f.calls["townhall"]++
	}
	return f.th, nil
}

func (f fakeSource) Connections(context.Context) ([]client.Connection, error) { return f.cs, nil }

func (f fakeSource) Health(context.Context) (client.HealthPage, error) { return f.hp, nil }

func (f fakeSource) Workflows(context.Context) (client.Workflows, error) {
	if f.calls != nil {
		f.calls["health"]++
	}
	return client.Workflows{Failures: []client.FailureRow{{ID: "wf-1", Name: "work", Error: "boom"}}, Queues: []client.QueueRow{{Name: "agents:deep"}}, Runners: []client.RunnerRow{{Name: "deep-1", Serves: []string{"agents:deep"}}}}, nil
}

func (f fakeSource) Trends(context.Context) (client.Trends, error) {
	if f.calls != nil {
		f.calls["trends"]++
	}
	return client.Trends{}, nil
}
func (f fakeSource) Reference(context.Context) (client.Reference, error) { return f.ref, nil }

func (f fakeSource) ThreadPage(_ context.Context, id string) (client.ThreadPage, error) {
	if id != "th-x" {
		return f.tp, errors.New("no thread " + id)
	}
	return f.tp, nil
}

// hostileSource is a snapshot whose every string is hostile, except the few that pick a branch:
// one attention row per severity, one agent row of each shape, one watch run.
func hostileSource() fakeSource {
	var f fakeSource
	keys := []string{"inbox:approval:def/watch", "inbox:direction:question", "inbox:direction:plan", "inbox:merge:answer",
		"inbox:direction:runner", "problem:runner-missing", "problem:town-stopped", "inbox:direction:answer"}
	f.th.Attention = make([]client.Attention, len(keys))
	f.th.Agents.Rows = make([]client.AgentRow, 3)
	f.th.Investigations = make([]client.InvRow, 3)
	n := 0
	fillHostile(reflect.ValueOf(&f.th).Elem(), &n)
	for i, k := range keys {
		f.th.Attention[i].Key, f.th.Attention[i].Severity = k, map[int]string{5: "broken", 6: "degraded", 7: "note"}[i]
		if i < 5 {
			f.th.Attention[i].Severity = "blocked"
		}
	}
	f.th.Agents.Rows[0].State, f.th.Agents.Rows[1].State, f.th.Agents.Rows[2].Task = "running", "parked", ""
	for i, g := range []string{"waiting", "running", "ended"} {
		f.th.Investigations[i].Group, f.th.Investigations[i].Steps[0].Current = g, true
	}
	fillHostile(reflect.ValueOf(&f.tp).Elem(), &n)
	fillHostile(reflect.ValueOf(&f.kp).Elem(), &n)
	f.kp.Types[0].Count = 30 // more than it lists
	fillHostile(reflect.ValueOf(&f.cs).Elem(), &n)
	f.cs[0].State, f.cs[1].State = "active", "revoked"
	fillHostile(reflect.ValueOf(&f.hp).Elem(), &n)
	f.hp.State = "degraded"
	fillHostile(reflect.ValueOf(&f.ref).Elem(), &n)
	f.tp.Inbox[0].State = "open"
	return f
}

func get(t *testing.T, h http.Handler, path string) (*http.Response, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7700"+path, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Result(), string(b)
}

// TestNoLogin: the page opens with no login; it carries its security headers.
func TestNoLogin(t *testing.T) {
	v := New(hostileSource(), hostiles[0])
	res, body := get(t, v.Handler(), "/")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("the page: %d\n%s", res.StatusCode, body)
	}
	checkPage(t, "layout", body)
	for k, want := range map[string]string{"X-Frame-Options": "DENY", "X-Content-Type-Options": "nosniff"} {
		if res.Header.Get(k) != want {
			t.Errorf("%s: %q", k, res.Header.Get(k))
		}
	}
	if res, _ := get(t, v.Handler(), "/login?code=x"); res.StatusCode != http.StatusNotFound {
		t.Errorf("a login page is still served: %d", res.StatusCode)
	}
}

func TestOnlyGetFromThisMachine(t *testing.T) {
	v := New(hostileSource(), "home")
	h := v.Handler()
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := httptest.NewRequest(m, "http://127.0.0.1:7700/", strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "http://attacker.example:7700/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("another host name (DNS rebinding): %d", rec.Code)
	}
}

// TestTownHallPage: the page and every fragment render a snapshot whose every string is hostile;
// the harness finds nothing unescaped, nothing that submits, no URL outside the core.
func TestTownHallPage(t *testing.T) {
	v := New(hostileSource(), "home")
	h := v.Handler()
	res, body := get(t, h, "/")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page: %d\n%s", res.StatusCode, body)
	}
	checkPage(t, "townhall", body)
	for _, want := range []string{`<script src="/static/townhall.js" defer></script>`,
		`id="down" class="downbar" hidden`, "Inbox", "Problems", "notes</summary>",
		`<a href="#needs" data-tab="needs" data-n="5" class="hot">Inbox<b class="badge">5</b></a>`, `<a id="bell" class="muted" href="#notify" hidden>notify me</a>`, `<summary>task and result</summary>`, `href="#running"`, `href="#threads"`,
		`<section class="card tab" id="needs">`, `<section class="card tab" id="running">`, `<section class="card tab" id="threads">`,
		`<div id="p-investigations" class="sub">`, `<aside class="side">`, `<div class="nlabel">Runtime</div>`, `<div class="nlabel">Context</div>`, `<div class="nlabel">Configuration</div>`, `class="step current st-`, "the next round the Mayor proposes",
		`<section class="card tab" id="knowledge">`, `<canvas id="graph"`, `<script src="/static/graph.js" defer></script>`, "Decisions", "Edges (2)",
		"<code>pw know describe ", "the 2 most recently active of 30"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, p := range parts {
		res, body := get(t, h, "/townhall/part/"+p)
		if res.StatusCode != http.StatusOK || strings.Contains(body, "<html") {
			t.Errorf("part %s: %d", p, res.StatusCode)
		}
		if p == "attention" || p == "threads" || p == "recent" || p == "agents" || p == "investigations" || p == "knowledge" {
			checkPage(t, "part "+p, body)
		} else if strings.Contains(body, hostiles[0]) || strings.Contains(body, hostiles[1]) {
			t.Errorf("part %s: unescaped", p)
		}
	}
	if res, _ := get(t, h, "/townhall/part/nope"); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown part: %d", res.StatusCode)
	}
	for _, js := range []string{"townhall.js", "graph.js"} {
		if res, _ := get(t, h, "/static/"+js); res.StatusCode != http.StatusOK {
			t.Errorf("script %s: %d", js, res.StatusCode)
		}
	}
}

// TestThreadPage: the Thread page renders a Thread whose every string is hostile; an unknown Thread is
// a 404 that shows its id escaped.
func TestThreadPage(t *testing.T) {
	v := New(hostileSource(), "home")
	h := v.Handler()
	res, body := get(t, h, "/threads/th-x")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("thread: %d\n%s", res.StatusCode, body)
	}
	checkPage(t, "thread", body)
	for _, want := range []string{"Investigation", "Inbox items", "pw work log", `class="copy"`, "What it was given", "pw work given"} {
		if !strings.Contains(body, want) {
			t.Errorf("thread page lacks %q", want)
		}
	}
	// Each row says who wrote its body and who replied (it printed " wrote:" with no author).
	f := hostileSource()
	f.tp.Inbox[0].Author, f.tp.Inbox[0].RepliedBy = "session", "overseer"
	v2 := New(f, "home")
	_, labelled := get(t, v2.Handler(), "/threads/th-x")
	for _, want := range []string{`<div class="label">session wrote:</div>`, `<div class="label">reply by overseer:</div>`} {
		if !strings.Contains(labelled, want) {
			t.Errorf("thread page lacks %q", want)
		}
	}
	res, body = get(t, h, "/threads/%3Cscript%3Ealert(1)%3C%2Fscript%3E")
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown thread: %d", res.StatusCode)
	}
	checkPage(t, "thread 404", body)
}

// TestNeedsYouRows: a blocked row shows criticality, who asked, the exact thing, what approving
// means (with no agent text in it) and the command. The page is view-only.
func TestNeedsYouRows(t *testing.T) {
	var f fakeSource
	f.th.Attention = []client.Attention{
		{ID: "item-watch", Key: "inbox:approval:def/watch", Severity: "blocked", Effect: "more reach", Kind: "approval",
			Subject: "def:watch/pods@2", Thread: "th-health", Title: "Watch pods v2 was proposed", Asker: "the Mayor", Body: hostiles[0],
			Command: "pw watch approve pods", ByOverseer: true,
			What: &client.What{Name: "pods", Version: 2, Every: "1m", Connections: []string{"kube-sample"}, Reads: []string{hostiles[1]}, Trial: "ok true, 0 findings"}},
		{ID: "item-plan", Key: "inbox:direction:plan", Severity: "blocked", Effect: "reply", Kind: "direction", Subject: "inv:ik1", Investigation: "ik1",
			Thread: "th-a", Title: "Direction: investigation ik1 needs a plan", Asker: "the Mayor", Body: "The Mayor wants another round: " + hostiles[0],
			What: &client.What{Reason: hostiles[0], Steps: []client.InvStep{{ID: "logs", Do: "agent", State: "proposed", Text: hostiles[1]}}}},
	}
	v := New(f, "home")
	_, body := get(t, v.Handler(), "/townhall/part/attention")
	checkPage(t, "attention", body)
	for _, want := range []string{
		`<b class="badge b-decide">approval</b>`, `<span class="c">more reach</span>`,
		`asked by <b>the Mayor</b>`,
		`Approving runs this script every <b>1m</b> on your machine, with the town's connections in its environment (it names <b>kube-sample</b>), until you pause it.`,
		`the tool calls in its script, as the Mayor wrote them:`,
		`the proposed round (1 steps), as the Mayor wrote it:`,
		`Confirming runs these steps as the next round`,
		`<code>pw watch approve pods</code>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("attention lacks %q", want)
		}
	}
	for _, m := range regexp.MustCompile(`(?s)<p class="means">.*?</p>`).FindAllString(body, -1) {
		if strings.Contains(m, "alert") {
			t.Errorf("agent text in what approving means: %s", m)
		}
	}
	if strings.Contains(body, "row-actions") {
		t.Errorf("the page is view-only: no action hooks")
	}
}

// TestLinks: untrusted text becomes escaped HTML in which only http(s) URLs and owner/repo#123
// references are links, each opening in a new tab; no other scheme, tag or attribute gets through.
func TestLinks(t *testing.T) {
	a := func(href, text string) string {
		return `<a href="` + href + `" target="_blank" rel="noopener noreferrer">` + text + `</a>`
	}
	for in, want := range map[string]string{
		"see https://example.com/a?b=1&c=2.":    "see " + a("https://example.com/a?b=1&amp;c=2", "https://example.com/a?b=1&amp;c=2") + ".",
		"(http://shop.example/x)":               "(" + a("http://shop.example/x", "http://shop.example/x") + ")",
		"acme/shop#12 is open":                  a("https://github.com/acme/shop/issues/12", "acme/shop#12") + " is open",
		"fixed in acme/k8s.config#7, acme/b#8.": "fixed in " + a("https://github.com/acme/k8s.config/issues/7", "acme/k8s.config#7") + ", " + a("https://github.com/acme/b/issues/8", "acme/b#8") + ".",
		"https://github.com/acme/shop/pull/3#x": a("https://github.com/acme/shop/pull/3#x", "https://github.com/acme/shop/pull/3#x"),
		"path/to/x#3 and ./a/b#4":               "path/to/x#3 and ./a/b#4",
		"javascript:alert(1)":                   "javascript:alert(1)",
		"data:text/html,<script>x</script>":     "data:text/html,&lt;script&gt;x&lt;/script&gt;",
		"JavaScript://x.com/%0aalert(1)":        "JavaScript://x.com/%0aalert(1)",
		"http://) and https://":                 "http://) and https://",
		`https://x.com/"onmouseover="alert(1)`:  a("https://x.com/", "https://x.com/") + "&#34;onmouseover=&#34;alert(1)",
		`<a href="https://evil.example">y</a>`:  "&lt;a href=&#34;" + a("https://evil.example", "https://evil.example") + "&#34;&gt;y&lt;/a&gt;",
		"https://x.com/<img src=x onerror=a()>": a("https://x.com/", "https://x.com/") + "&lt;img src=x onerror=a()&gt;",
		"https://x.com/'onclick='a()":           a("https://x.com/", "https://x.com/") + "&#39;onclick=&#39;a()",
	} {
		if got := string(links(in)); got != want {
			t.Errorf("links(%q)\n got %s\nwant %s", in, got, want)
		}
	}
}

// TestActivityAndHeader: the stopped banner is the header's, so it shows on every tab; Activity
// has the residents and one table of everything on a schedule, with the late figure and the
// commands; an inbox row opens with its id, then its Thread and what it asks.
func TestActivityAndHeader(t *testing.T) {
	var f fakeSource
	at := time.Now()
	f.th.Town.Stop = &client.Stopped{By: "session", Since: at}
	late := int64(1500)
	f.th.Watches.Next = []client.NextRun{{Name: "pods", Kind: "watch", Short: "watch-1", State: "active", EveryMin: 5, At: at, LateMs: &late,
		Controls: []client.Control{{Name: "pause", Cmd: "pw watch pause pods"}}},
		{Name: "nightly", Kind: "job", State: "paused", Cron: "0 0 2 * * *"}, {Name: "town:upkeep", Kind: "upkeep", State: "active", Cron: "CRON_TZ=UTC 0 30 3 * * *", At: at}}
	f.th.Residents = []client.Resident{{Name: "Doctor", What: "no AI", Starts: "every hour", When: "within the hour after its last round"},
		{Name: "Theme filer", What: "haiku", Starts: "a Thread opening", Last: &at, Result: "result, filed 2 of 2", When: "when a Thread opens"}}
	f.th.Attention = []client.Attention{{ID: "direction-shop-12", Short: "item-7", Key: "inbox:direction:question", Severity: "blocked", Kind: "direction",
		Subject: "inv:ik1", About: "The shop is slow, see acme/shop#12", Ask: "Restart the pods? " + hostiles[0], Command: `pw reply direction-shop-12 "<text>"`}}
	h := New(f, "home").Handler()
	_, header := get(t, h, "/townhall/part/header")
	_, watches := get(t, h, "/townhall/part/watches")
	_, agents := get(t, h, "/townhall/part/agents")
	_, inbox := get(t, h, "/townhall/part/attention")
	if !strings.Contains(header, `id="town-stopped"`) || !strings.Contains(header, "<code>pw start</code>") || strings.Contains(watches, "town-stopped") {
		t.Errorf("the banner is not the header's: %s", header)
	}
	if n := strings.Count(watches, "<table"); n != 2 || strings.Count(watches, `id="schedules"`) != 1 || !strings.Contains(watches, "<td>1.5s</td>") ||
		!strings.Contains(watches, "<code>pw watch pause pods</code>") || !strings.Contains(watches, `nightly <span class="muted">job</span>`) ||
		!strings.Contains(watches, `town:upkeep <span class="muted">upkeep</span>`) || !strings.Contains(watches, "not while paused") {
		t.Errorf("Activity's schedules (%d tables): %s", n, watches)
	}
	if !strings.Contains(agents, `<td><b>Doctor</b></td><td>no AI</td>`) || !strings.Contains(agents, `<span class="muted">no record</span>`) ||
		!strings.Contains(agents, "result, filed 2 of 2") || !strings.Contains(agents, "within the hour after its last round") {
		t.Errorf("residents: %s", agents)
	}
	checkPage(t, "attention", strings.Replace(inbox, `href="https://github.com/acme/shop/issues/12"`, `href="#gh"`, 1)) // the one link out is the reference
	if !regexp.MustCompile(`<span class="t"><b class="sid">item-7</b> The shop is slow, see <a href="https://github.com/acme/shop/issues/12" target="_blank" rel="noopener noreferrer">acme/shop#12</a><span class="sub">Restart the pods\? &lt;script&gt;`).MatchString(inbox) ||
		!strings.Contains(inbox, `<code>pw reply direction-shop-12 &#34;&lt;text&gt;&#34;</code>`) {
		t.Errorf("the inbox row: %s", inbox)
	}
}

// Every page of the manual renders, has a title in the tree and passes the page's rules; the
// Documentation tab is the last tab.
func TestDocs(t *testing.T) {
	v := New(hostileSource(), "t")
	for page, title := range docTitles {
		if v.pages.Lookup("doc-"+page) == nil {
			t.Errorf("%s (%s) has a title and no page", page, title)
			continue
		}
		res, body := get(t, v.Handler(), "/townhall/part/docs?doc="+page)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, "<h2>"+title+"</h2>") {
			t.Errorf("%s: status %d, title %q not on the page", page, res.StatusCode, title)
		}
		for _, h := range hostiles[:2] {
			if strings.Contains(body, h) {
				t.Errorf("%s: unescaped %q", page, h)
			}
		}
		if regexp.MustCompile(`(?i)<form|<input|<textarea|<select|<button`).MatchString(body) {
			t.Errorf("%s: the manual submits nothing and has no button", page)
		}
	}
	var b strings.Builder
	if err := v.pages.ExecuteTemplate(&b, "part-tabs", hallData{}); err != nil || !strings.HasSuffix(strings.TrimSpace(b.String()), `data-tab="docs">Documentation</a></div>`) {
		t.Errorf("the tabs do not end with Documentation: %v\n%s", err, b.String())
	}
}

// TestShownTabsReadWhenShown: the whole page reads neither Health's workflows and queues nor the Trends; each tab's
// part reads its own once and not the Town Hall snapshot, Health its failures, queues and runners
// too; Activity, refreshed on every tick, reads the snapshot only.
func TestShownTabsReadWhenShown(t *testing.T) {
	f := fakeSource{calls: map[string]int{}}
	get := func(path string) string {
		w := httptest.NewRecorder()
		New(f, "test").Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://127.0.0.1"+path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.String()
	}
	if b := get("/"); f.calls["health"]+f.calls["trends"] != 0 || !strings.Contains(b, `href="/townhall/part/trends"`) || !strings.Contains(b, `href="/townhall/part/health"`) {
		t.Fatalf("the whole page read %v", f.calls)
	}
	clear(f.calls)
	for _, tab := range []string{"trends", "health"} {
		b := get("/townhall/part/" + tab)
		if f.calls[tab] != 1 || f.calls["townhall"] != 0 {
			t.Fatalf("the %s part read it %d times, the snapshot %d", tab, f.calls[tab], f.calls["townhall"])
		}
		if tab == "health" && (!regexp.MustCompile(`<b>agents:deep</b>.*\n<td>deep-1 </td>`).MatchString(b) ||
			!strings.Contains(b, "<h3>Last failures (1)</h3>") || !strings.Contains(b, `<details data-k="workflows" id="workflows"><summary>Workflows and queues</summary>`)) {
			t.Fatalf("the health part shows not its own failures, queue and runner: %s", b)
		}
	}
	clear(f.calls)
	for _, p := range []string{"agents", "watches", "header"} {
		get("/townhall/part/" + p)
	}
	if f.calls["health"]+f.calls["trends"] != 0 {
		t.Fatalf("the tick's parts read %v", f.calls)
	}
}
