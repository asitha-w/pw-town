package view

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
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

// TestNoLogin: the page opens with no login; it carries its security headers.
func TestNoLogin(t *testing.T) {
	v := newView(hostileSource(), hostiles[0])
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
	v := newView(hostileSource(), "home")
	h := v.Handler()
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch} {
		req := keyed(httptest.NewRequest(m, "http://127.0.0.1:7700/", strings.NewReader("{}")))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
	req := keyed(httptest.NewRequest(http.MethodGet, "http://attacker.example:7700/", nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("another host name (DNS rebinding): %d", rec.Code)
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

type fakeSource struct {
	h     client.Hall
	wp    client.WorkPage
	kp    client.KnowPage
	cs    []client.Connection
	hp    client.HealthPage
	ref   client.Reference
	defs  []client.DefRow
	cr    []client.CallRow
	rs    []client.Runner
	calls map[string]int // reads of the tabs read only when shown, when set
}

func (f fakeSource) Calls(context.Context) ([]client.CallRow, error)  { return f.cr, nil }
func (f fakeSource) Runners(context.Context) ([]client.Runner, error) { return f.rs, nil }

func (f fakeSource) KnowledgePage(context.Context, string, int, client.KnowFilter) (client.KnowPage, error) {
	return f.kp, nil
}

func (f fakeSource) Hall(context.Context) (client.Hall, error) {
	if f.calls != nil {
		f.calls["hall"]++
	}
	return f.h, nil
}

func (f fakeSource) Connections(context.Context) ([]client.Connection, error) { return f.cs, nil }
func (f fakeSource) Health(context.Context) (client.HealthPage, error)        { return f.hp, nil }
func (f fakeSource) Reference(context.Context) (client.Reference, error)      { return f.ref, nil }
func (f fakeSource) Definitions(context.Context) ([]client.DefRow, error)     { return f.defs, nil }

func (f fakeSource) Workflows(context.Context) (client.Workflows, error) {
	if f.calls != nil {
		f.calls["health"]++
	}
	return client.Workflows{Failures: []client.FailureRow{{ID: "wf-1", Name: "work", Error: "boom"}}, Queues: []client.QueueRow{{Name: "agents:deep"}}}, nil
}

func (f fakeSource) Trends(context.Context) (client.Trends, error) {
	if f.calls != nil {
		f.calls["trends"]++
	}
	return client.Trends{}, nil
}

func (f fakeSource) WorkPage(_ context.Context, id string) (client.WorkPage, error) {
	if id != "work-7" {
		return f.wp, errors.New("no Work " + id)
	}
	return f.wp, nil
}

// hostileSource is a snapshot and a Work page whose every string is hostile.
func hostileSource() fakeSource {
	var f fakeSource
	n := 0
	for _, v := range []any{&f.h, &f.wp, &f.kp, &f.cs, &f.hp, &f.ref, &f.defs, &f.cr, &f.rs} {
		fillHostile(reflect.ValueOf(v).Elem(), &n)
	}
	f.kp.Types[0].Count = 30
	f.cs[0].State, f.cs[1].State = "active", "revoked"
	f.hp.State = "degraded"
	f.h.Problems[0].Severity, f.h.Problems[1].Severity = "broken", "note"
	f.h.Schedules[0].State, f.h.Schedules[1].State = "paused", "backoff"
	f.wp.Live = true
	return f
}

// TestTownHallPage: the page and every fragment render a snapshot whose every string is hostile.
func TestTownHallPage(t *testing.T) {
	h := newView(hostileSource(), "home").Handler()
	res, body := get(t, h, "/")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("page: %d\n%s", res.StatusCode, body)
	}
	checkPage(t, "townhall", body)
	for _, want := range []string{`<script src="/static/townhall.js" defer></script>`, `id="down" class="downbar" hidden`,
		`<a href="#needs" data-tab="needs" data-n="2" class="hot">Inbox<b class="badge">2</b></a>`, `<section class="card tab" id="finished">`,
		`<section class="card tab" id="definitions">`, `id="residents"`, `id="schedules"`, "notes</summary>", `<canvas id="graph"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	for _, p := range parts {
		res, body := get(t, h, "/townhall/part/"+p)
		if res.StatusCode != http.StatusOK || strings.Contains(body, "<html") {
			t.Errorf("part %s: %d", p, res.StatusCode)
		}
		if p == "inbox" || p == "activity" || p == "calls" || p == "finished" || p == "knowledge" || p == "playbooks" || p == "connections" {
			checkPage(t, "part "+p, body)
		} else if strings.Contains(body, hostiles[0]) || strings.Contains(body, hostiles[1]) {
			t.Errorf("part %s: unescaped", p)
		}
	}
	if res, _ := get(t, h, "/townhall/part/nope"); res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown part: %d", res.StatusCode)
	}
}

// TestInboxAndHeader: an item shows its Work, its question with its links opening in a new tab,
// and its exact reply commands; a token in the question is masked by the core (here, already);
// the stop banner is the header's.
func TestInboxAndHeader(t *testing.T) {
	var f fakeSource
	at := time.Now()
	f.h.Town.Stop = &client.Stopped{By: "session", Since: at}
	f.h.Inbox = []client.Item{{Wait: client.Wait{Item: "item-4", Work: "work_a1", Question: "Restart the pods? see acme/shop#12 and https://example.com/x " + hostiles[0],
		Options: []string{"yes", "no"}, Since: at}, WorkID: "work-7", Title: "The shop is slow", Replies: []string{"pw reply item-4 yes", "pw reply item-4 no"}}}
	h := newView(f, "home").Handler()
	_, header := get(t, h, "/townhall/part/header")
	_, inbox := get(t, h, "/townhall/part/inbox")
	if !strings.Contains(header, `id="town-stopped"`) || !strings.Contains(header, "<code>pw start</code>") {
		t.Errorf("no stop banner in the header: %s", header)
	}
	for _, want := range []string{`<details class="item" data-k="it/item-4" open>`, `<b class="badge b-decide">item-4</b>`, `<code>pw reply item-4 yes</code>`, `<code>pw reply item-4 no</code>`,
		`<a href="https://github.com/acme/shop/issues/12" target="_blank" rel="noopener noreferrer">acme/shop#12</a>`,
		`<a href="https://example.com/x" target="_blank" rel="noopener noreferrer">https://example.com/x</a>`, `<a href="/work/work_a1">work-7</a>`} {
		if !strings.Contains(inbox, want) {
			t.Errorf("the inbox lacks %q", want)
		}
	}
	checkPage(t, "inbox", regexp.MustCompile(`href="https://[^"]*"`).ReplaceAllString(inbox, `href="#out"`))
}

// TestActivity: the residents, a live Work with its run, and one table of schedules.
func TestActivity(t *testing.T) {
	var f fakeSource
	at := time.Now()
	f.h.Residents = []client.Resident{{Name: "the Doctor", What: "health checks, no AI", Alive: true, Schedule: "every hour", Last: &at, Result: "healthy"},
		{Name: "runner deep-1", What: "runs agents:deep"}}
	f.h.Works = []client.WorkRow{{ID: "work-7", Ref: "work_a1", Title: "The shop is slow", Theme: "pods", Phase: "running", Round: 2, SpentUSD: 0.42, StartedAt: at,
		Said: []client.Said{{Text: "look at the cache first", At: at}}, Runs: []client.RunRow{{ID: "run-12", Step: "logs", Profile: "deep", Status: "running", Turns: 5, Last: "kubectl get pods", Started: at}}}}
	f.h.Schedules = []client.Schedule{{ID: "watch-3", Name: "pods", Kind: "watch", Every: "5m", State: "active", Next: at, LiveWorks: 1,
		Controls: []client.Control{client.DefControl("pause", "watch-3", "watch", "pods")}}, {Name: "nightly", Kind: "job", State: "paused"}}
	_, b := get(t, newView(f, "home").Handler(), "/townhall/part/activity")
	for _, want := range []string{`<td><b>the Doctor</b></td><td>health checks, no AI</td><td><span class="wstate active">● yes</span>`, `<span class="wstate paused">❚❚ no</span>`,
		`<b class="sid">work-7</b> The shop is slow`, "round 2 · $0.42", `<b class="sid">run-12</b>`, "<code>kubectl get pods</code>", "look at the cache first",
		`<code>pw pause watch-3</code>`, `nightly <span class="muted">job</span>`, "not while paused", `<a href="/work/work_a1">Open work-7</a>`} {
		if !strings.Contains(b, want) {
			t.Errorf("Activity lacks %q", want)
		}
	}
	if strings.Count(b, `id="schedules"`) != 1 {
		t.Errorf("not one schedules table")
	}
}

// TestWorkPage: a live Work's page shows a run's given (its masked prompt) and its steps; a
// finished Work found by its record shows how it ended and its knowledge node; an unknown Work is
// a 404 with its id escaped.
func TestWorkPage(t *testing.T) {
	h := newView(hostileSource(), "home").Handler()
	res, body := get(t, h, "/work/work-7")
	if res.StatusCode != http.StatusOK {
		t.Fatalf("work: %d\n%s", res.StatusCode, body)
	}
	checkPage(t, "work", body)
	at := time.Now()
	var f fakeSource
	f.wp = client.WorkPage{Work: client.WorkRow{ID: "work-7", Ref: "work_a1", Title: "The shop is slow", Phase: "running"}, Live: true,
		Runs: []client.RunRow{{ID: "run-12", Step: "logs", Profile: "deep", Status: "done", Outcome: "ok", Found: "the cache is cold", Started: at, Ended: at.Add(time.Minute),
			Given: &client.Given{Run: "run-12", Prompt: "token ****", Model: "sonnet", Uses: []string{"kube-sample"}},
			Steps: []client.RunStep{{ID: 0, Name: "claim", Start: at, Ms: 12}, {ID: 1, Name: "agent", Start: at, Ms: 60000}}}},
		Story: []client.StoryLine{{At: at, What: "start", Text: "ask: The shop is slow"}}}
	_, b := get(t, newView(f, "home").Handler(), "/work/work-7")
	for _, want := range []string{"What it was given", `<pre class="quote raw">token ****</pre>`, "kube-sample", "Its steps (2)", "<td>claim</td>", "the cache is cold", "<b>start</b>"} {
		if !strings.Contains(b, want) {
			t.Errorf("the Work page lacks %q", want)
		}
	}
	f.wp = client.WorkPage{Work: client.WorkRow{ID: "work-7", Ref: "work_a1", Title: "The shop is slow"}, Pruned: true, Node: "work/work-7", NodeText: "the cache was cold",
		Record: &client.Finished{Record: "record-812", Outcome: "answered", Rounds: 2, CostUSD: 1.5, At: at}}
	_, b = get(t, newView(f, "home").Handler(), "/work/work-7")
	for _, want := range []string{"How it ended", "<b>answered</b>", "record-812", `<a href="/?node=work%2fwork-7#knowledge">work/work-7</a>`, "Its runs are no longer kept",
		`<code>pw again work-7 "what was wrong"</code>`, `<code>pw show work-7</code>`} {
		if !strings.Contains(b, want) {
			t.Errorf("the finished Work page lacks %q", want)
		}
	}
	res, body = get(t, h, "/work/%3Cscript%3Ealert(1)%3C%2Fscript%3E")
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown Work: %d", res.StatusCode)
	}
	checkPage(t, "work 404", body)
}

// Every page of the manual renders, has a title in the tree and speaks v2; the Documentation tab
// is the last tab.
func TestDocs(t *testing.T) {
	v := newView(hostileSource(), "t")
	for page, title := range docTitles {
		if v.pages.Lookup("doc-"+page) == nil {
			t.Errorf("%s (%s) has a title and no page", page, title)
			continue
		}
		res, body := get(t, v.Handler(), "/townhall/part/docs?doc="+page)
		if res.StatusCode != http.StatusOK || !strings.Contains(body, "<h2>"+title+"</h2>") {
			t.Errorf("%s: status %d, title %q not on the page", page, res.StatusCode, title)
		}
		if strings.Contains(body, hostiles[0]) || regexp.MustCompile(`(?i)<form|<input|<button|\bthreads?\b|investigation`).MatchString(body) {
			t.Errorf("%s: unescaped, a button, or a v1 word", page)
		}
	}
	var b strings.Builder
	if err := v.pages.ExecuteTemplate(&b, "part-tabs", data{}); err != nil || !strings.HasSuffix(strings.TrimSpace(b.String()), `data-tab="docs">Documentation</a></div>`) {
		t.Errorf("the tabs do not end with Documentation: %v\n%s", err, b.String())
	}
}

// TestShownTabsReadWhenShown: the whole page reads neither Health's workflows nor the Trends; each
// is read by its own part, which does not read the snapshot.
func TestShownTabsReadWhenShown(t *testing.T) {
	f := fakeSource{calls: map[string]int{}}
	h := newView(f, "test").Handler()
	if _, b := get(t, h, "/"); f.calls["health"]+f.calls["trends"] != 0 || !strings.Contains(b, `href="/townhall/part/trends"`) {
		t.Fatalf("the whole page read %v", f.calls)
	}
	clear(f.calls)
	for _, tab := range []string{"trends", "health"} {
		_, b := get(t, h, "/townhall/part/"+tab)
		if f.calls[tab] != 1 {
			t.Fatalf("the %s part read it %d times", tab, f.calls[tab])
		}
		if tab == "health" && !strings.Contains(b, "<h3>Last failures (1)</h3>") {
			t.Fatalf("the health part shows not its failures: %s", b)
		}
	}
	if f.calls["hall"] != 1 { // health reads the snapshot for its problems; trends does not
		t.Fatalf("the snapshot was read %d times", f.calls["hall"])
	}
}
func get(t *testing.T, h http.Handler, path string) (*http.Response, string) {
	t.Helper()
	req := keyed(httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7700"+path, nil))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Result(), string(b)
}

// TestStorageShapeNamesTheSchema: the Data storage shape page names every table the schema files
// create and every set of town.enums with each of its values, so the page cannot drift from them.
func TestStorageShapeNamesTheSchema(t *testing.T) {
	var schema strings.Builder
	files, _ := filepath.Glob("../store/migrations/*.sql")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		schema.Write(b)
	}
	enums, err := os.ReadFile("../store/enums.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, page := get(t, newView(fakeSource{}, "t").Handler(), "/townhall/part/docs?doc=storage")
	tables := regexp.MustCompile(`(?i)create table (\w+)\.(\w+)`).FindAllStringSubmatch(schema.String(), -1)
	if len(tables) != 13 {
		t.Errorf("%d tables in the schema files; the page draws thirteen: check it", len(tables))
	}
	for _, m := range tables {
		if !strings.Contains(page, m[1]+"."+m[2]) {
			t.Errorf("the page does not name table %s.%s", m[1], m[2])
		}
	}
	values := regexp.MustCompile(`\('([a-z-]+)', '([a-z-]+)'`).FindAllStringSubmatch(string(enums), -1)
	if len(values) < 30 {
		t.Fatalf("only %d enums values found in the schema files", len(values))
	}
	for _, m := range values {
		row := regexp.MustCompile(`<tr><td><code>` + regexp.QuoteMeta(m[1]) + `</code></td><td>([^<]*)</td>`).FindStringSubmatch(page)
		if row == nil {
			t.Errorf("the page does not name the enums set %s", m[1])
		} else if !slices.Contains(strings.Split(row[1], ", "), m[2]) {
			t.Errorf("the page's set %s lacks the value %s", m[1], m[2])
		}
	}
}

// TestTheModelOnThePage: with records shaped as a town writes them, the page shows each Work's
// level and the playbook version it stands on, a citizen, what a following Work waits on, every call
// through the door (read or change; carried, carried under leave, refused with its rule, lost, waiting
// for an absent runner), a pending leave with its command, how a Work ended (verified or only
// answered), each playbook's standing and misses, each connection's ceiling and runner, and the
// runners.
func TestTheModelOnThePage(t *testing.T) {
	at := time.Now().Add(-time.Hour)
	reviewed := at.Add(-time.Hour)
	var f fakeSource
	lv := &client.Level{Playbook: "playbook/deploy-bad-image-tag", Version: "e42ac83e284b", Level: "propose", Reviewed: true, ReviewedAt: &reviewed, Good: 2, Need: 3,
		Why: "reviewed; 2 of 3 good runs on this version since the last miss"}
	f.h.Works = []client.WorkRow{{ID: "work-21", Ref: "work_5f9a_1", Title: "Deployment web in namespace shop is not ready", Phase: "following", Citizen: true, Level: lv, StartedAt: at,
		Follow: &client.Follow{What: "verify", Landed: "changed", Command: "kubectl rollout status deployment/web -n shop through kube, showing: successfully rolled out", Since: &at}}}
	f.h.Inbox = []client.Item{{Wait: client.Wait{Item: "item-14", Work: "work_5f9a_1", Kind: "leave", Options: []string{"yes", "no"}, Since: at,
		Question: "An agent of this Work asks leave for one change it may not make on its own record:\n\n  kubectl set image deployment/web web=web:1.2 -n shop\n\nthrough kube"},
		WorkID: "work-21", Replies: []string{"pw reply item-14 yes", "pw reply item-14 no"}}}
	f.h.Finished = []client.Finished{{ID: "work-20", Ref: "work_04c5_1", Record: "record-809", Outcome: "verified", Closed: "shown", Changed: true, Playbook: lv.Playbook, Version: lv.Version, At: at, Node: "work/work-20", Level: "propose"},
		{ID: "work-19", Ref: "work_6b35_1", Record: "record-1076", Outcome: "answered", Closed: "unverified", Changed: true, Citizen: true, At: at,
			Help: "matched playbook playbook/deploy-bad-image-tag weakly: its level is not used (not every word of its when is in the goal)"}}
	f.rs = []client.Runner{{Name: "local", Where: "local", Serves: []string{"watches", "calls"}, Holds: []string{"kube"}, Seen: &at},
		{Name: "far", Where: "remote", Serves: []string{"calls"}, Holds: []string{"prod-kube"}, Waiting: 2}}
	f.cr = []client.CallRow{
		{ID: "record-992", At: at, Command: "kubectl set image deployment/web web=web:1.2 -n shop", Connection: "kube", Runner: "local", By: "citizen", Work: "work-21", Ref: "work_5f9a_1",
			State: "done", Change: "yes", Needs: "finish", Level: "look", Leave: "item-14"},
		{ID: "record-968", At: at, Command: "kubectl set image deployment/web web=web:1.2 -n shop", Connection: "kube", By: "citizen", Work: "work-21", Ref: "work_5f9a_1",
			State: "refused", Change: "yes", Needs: "finish", Level: "look", Rule: "a change through kube counts as finish; this Work is at look"},
		{ID: "record-990", At: at, Command: "kubectl get pods -n shop", Connection: "kube", Runner: "local", By: "worker", State: "done", Change: "no", Level: "look"},
		{ID: "record-991", At: at, Command: "kubectl get pods -n prod", Connection: "prod-kube", By: "worker", State: "running", Change: "no", Waiting: "waiting for runner far, never seen"},
		{ID: "record-993", At: at, Command: "kubectl get ns", Connection: "prod-kube", By: "worker", State: "lost", Change: "no"}}
	f.ref.Playbooks = []client.Playbook{{ID: lv.Playbook, Title: "a deployment's image tag does not exist", Reviewed: true}, {ID: "playbook/oom", Title: "raise a memory limit"}}
	f.ref.Levels = []client.Level{*lv, {Playbook: "playbook/oom", Version: "77aa", Level: "look", Need: 3, Why: "not reviewed: version 77aa"}}
	f.ref.Misses = []client.Miss{{At: at, Name: "came-back", Work: "work-12", Ref: "work_3e67_2", Playbook: lv.Playbook, Version: "4dc8da26ca2c"}}
	f.cs = []client.Connection{{ID: "connection-4", Name: "kube", Tool: "kubectl", Changes: "finish", Namespaces: []string{"shop"}, Runner: "local", State: "active", Agreement: "fix the shop"},
		{ID: "connection-5", Name: "prod-kube", Tool: "kubectl", Changes: "none", Runner: "far", State: "active"}}
	f.wp = client.WorkPage{Work: f.h.Works[0], Live: true, Calls: f.cr[:2]}
	h := newView(f, "home").Handler()
	for part, wants := range map[string][]string{
		"activity": {`<b class="sid">work-21</b> <span class="muted">citizen</span>`, "propose · round 0", `<span class="badge b-read">propose</span>`, `on <a href="/?node=playbook%2fdeploy-bad-image-tag#knowledge">playbook/deploy-bad-image-tag</a> version e42ac83e284b, reviewed · 2 of 3 good runs`,
			"<b>following:</b> changed, waiting for kubectl rollout status", "successfully rolled out</pre>", `its ledger <a href="/?node=work/work-21#knowledge">work/work-21</a>`,
			`<td><b>far</b></td><td>remote</td><td>calls</td><td>prod-kube</td>`,
			`<td><span class="sev-broken">never seen</span></td><td><b class="sev-degraded">2</b></td>`},
		"inbox": {`<b class="badge b-decide">item-14</b> <span class="muted">leave</span>`, "it asks leave for one change above its level", "kubectl set image deployment/web web=web:1.2 -n shop"},
		"calls": {"<h3>Refused (1)</h3>", "a change through kube counts as finish; this Work is at look", "carried <b>under leave item-14</b>, exit 0", "change, counts as finish",
			"<td>kube · local</td>", "waiting for runner far, never seen", "<b class=\"sev-degraded\">lost</b>", `<a href="/work/work_5f9a_1">work-21</a>`},
		"finished": {`<b class="badge b-running">verified</b> <span class="muted">shown</span>`, "verified: the proof was seen", "answered, never proven: it counts neither way",
			`playbook <a href="/?node=playbook%2fdeploy-bad-image-tag#knowledge">playbook/deploy-bad-image-tag</a> version e42ac83e284b`, "matched playbook playbook/deploy-bad-image-tag weakly",
			`<a href="?node=work%2fwork-20#knowledge">what it learned</a>`, "version e42ac83e284b · it ran at propose", "<span>Ended … ago</span>", `title="no node of its own`},
		"playbooks":   {"Playbooks (2, 1 not reviewed)", "not reviewed: version 77aa", "<td><b>came-back</b></td>", `<a href="/work/work_3e67_2">work-12</a>`},
		"connections": {"held by local", "a change counts as <b>finish</b>: carried for a Work at finish or above", "namespaces <b>shop</b>", "a change counts as <b>none</b>: read only, every change refused", "held by far"},
	} {
		_, b := get(t, h, "/townhall/part/"+part)
		for _, want := range wants {
			if !strings.Contains(b, want) {
				t.Errorf("%s lacks %q", part, want)
			}
		}
		if os.Getenv("PW_PAGE_OUT") != "" { // to look at: go test -run TheModel with PW_PAGE_OUT=<folder>
			os.WriteFile(filepath.Join(os.Getenv("PW_PAGE_OUT"), part+".html"), []byte(b), 0o644)
		}
	}
	_, b := get(t, h, "/work/work-7")
	for _, want := range []string{"<b>A citizen:</b>", "<h2>Calls <span class=\"muted\">(2,", "carried <b>under leave item-14</b>", `<span class="badge b-read">propose</span>`} {
		if !strings.Contains(b, want) {
			t.Errorf("the Work page lacks %q", want)
		}
	}
}

// newView is the page with a key, and keyed a request that holds it, as the page's own requests do
// once the link pw now prints was opened.
func newView(src Source, name string) *View {
	v := New(src, name)
	v.Key = "k"
	return v
}

func keyed(r *http.Request) *http.Request {
	r.AddCookie(&http.Cookie{Name: "pw_page_k", Value: "k"})
	return r
}
