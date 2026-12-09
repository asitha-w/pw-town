package api

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/town"
)

// TestKnowledgeWatches: the shipped GitHub sweep against a fake gh serving a fixture creates work nodes, refreshes them on a second run with
// an updated fixture and adds log lines, and keeps a priority you set; a run with a line whose
// relation the type does not declare fails and writes nothing; the shipped inventory against a fake
// kubectl creates cluster, namespace and workload nodes with their part_of links, and a run without
// one workload removes its link and keeps its node. Every command goes through pw x and the gate.
func TestKnowledgeWatches(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) {
		c.Runners = append(c.Runners, town.Runner{Name: "watcher", Where: "docker", Serves: []string{"watches"}, ExecutorIDs: []string{"runner-x1"}})
	})
	ctx := context.Background()
	pool := l.srv.Pool
	bin, fix := filepath.Dir(l.count), t.TempDir()
	copyFile := func(src, dst string) {
		t.Helper()
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(dst, b, 0o644)
	}
	os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncase \"$1 $2\" in\n\"search issues\") cat "+fix+"/issues.json ;;\n"+
		"\"search prs\") cat "+fix+"/prs.json ;;\n\"auth status\") echo 'Logged in to github.com account octo' ;;\n*) exit 9 ;;\nesac\n"), 0o755)
	os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\ncase \"$*\" in\n*current-context*) echo kind-pw-sample ;;\n"+
		"*) cat "+fix+"/kube.json ;;\nesac\n"), 0o755)
	state := func(name string) (ok bool, errText string) {
		var e *string
		pool.QueryRow(ctx, `select labels->>'outcome' = 'ok', body->>'error' from town.record where kind = 'watch' and name = $1
			and labels->>'run' = 'tick' order by id desc limit 1`, name).Scan(&ok, &e)
		if e != nil {
			errText = *e
		}
		return
	}
	asset := func(name string) string {
		b, err := os.ReadFile(filepath.Join("..", "..", "assets", "watches", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	node := func(id string) *client.KnowNode {
		t.Helper()
		n, err := know.Get(ctx, pool, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		return n
	}
	logs := func(id string) []client.KnowEntry {
		es, _ := know.Entries(ctx, pool, id, "log", 0)
		return es
	}

	t.Run("github sweep", func(t *testing.T) {
		addWatch(t, l, "github-sweep", 1, "active", asset("github-sweep.py"))
		copyFile("testdata/github/issues.json", fix+"/issues.json")
		copyFile("testdata/github/prs.json", fix+"/prs.json")
		tick(t, l, flow.WatchTickIn{Name: "github-sweep", Kind: "tick"})
		if ok, e := state("github-sweep"); !ok {
			t.Fatalf("first run failed: %s", e)
		}
		var n int
		pool.QueryRow(ctx, `select count(*) from knowledge.nodes where type = 'work' and updated_by = 'producer:github-sweep'`).Scan(&n)
		w := node("work/product-431")
		if n != 7 || w.Fields["gh_state"] != "open" || w.Fields["stage"] != "active" || w.Fields["priority"] != 2.0 ||
			w.Fields["priority_by"] != "sweep" || w.Title != "order-api creates a second order on a client retry" {
			t.Fatalf("%d nodes; %+v", n, w)
		}
		if es := logs("work/platform-455"); len(es) != 1 || !strings.Contains(es[0].Text, "waits for your review") {
			t.Fatalf("review PR log %+v", es)
		}
		if _, err := know.Update(ctx, pool, know.Human, "work/product-431", client.KnowPatch{Fields: map[string]any{"priority": 5}}); err != nil {
			t.Fatal(err)
		}
		copyFile("testdata/github/issues-2.json", fix+"/issues.json")
		tick(t, l, flow.WatchTickIn{Name: "github-sweep", Kind: "tick"})
		if ok, e := state("github-sweep"); !ok {
			t.Fatalf("second run failed: %s", e)
		}
		w = node("work/product-431")
		if w.Fields["gh_updated"] != "2026-09-20T11:00:00Z" || w.Fields["priority"] != 5.0 || w.Fields["priority_by"] != know.Human {
			t.Fatalf("after the second run: %+v", w.Fields)
		}
		if es := logs("work/product-431"); len(es) != 2 {
			t.Fatalf("431 log lines %d, want 2 (one per change on GitHub)", len(es))
		}
		if es := logs("work/platform-362"); len(es) != 1 {
			t.Fatalf("362 unchanged on GitHub: %d log lines, want 1", len(es))
		}
	})

	t.Run("undeclared relation fails the run", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "out")
		os.WriteFile(out, []byte(`{"node": "system/fresh", "type": "system", "fields": {"kind": "repo"}}`+"\n"+
			`{"node": "system/fresh2", "type": "system", "links": [{"rel": "concerns", "to": "system/fresh"}]}`+"\n"), 0o644)
		addWatch(t, l, "kn", 1, "active", "#!/bin/sh\n# pw-watch: kn\n# every: 1m\n# output: knowledge\ncat "+out+"\n")
		tick(t, l, flow.WatchTickIn{Name: "kn", Kind: "tick"})
		if ok, e := state("kn"); ok || !strings.Contains(e, "no relation \"concerns\"") {
			t.Fatalf("ok=%v err=%q", ok, e)
		}
		for _, id := range []string{"system/fresh", "system/fresh2"} {
			if _, err := know.Get(ctx, pool, id); err == nil {
				t.Fatalf("%s was written by a failed run", id)
			}
		}
	})

	t.Run("inventory", func(t *testing.T) {
		kube := func(workloads ...string) {
			items := []string{`{"kind": "Namespace", "metadata": {"name": "shop"}}`, `{"kind": "Namespace", "metadata": {"name": "kube-system"}}`,
				`{"kind": "Deployment", "metadata": {"namespace": "kube-system", "name": "coredns"}}`}
			items = append(items, workloads...)
			os.WriteFile(fix+"/kube.json", []byte(`{"kind": "List", "items": [`+strings.Join(items, ",")+`]}`), 0o644)
		}
		web := `{"kind": "Deployment", "metadata": {"namespace": "shop", "name": "web"}}`
		db := `{"kind": "StatefulSet", "metadata": {"namespace": "shop", "name": "db"}}`
		addWatch(t, l, "inventory-kube", 1, "active", asset("inventory-kube.py"))
		kube(web, db)
		tick(t, l, flow.WatchTickIn{Name: "inventory-kube", Kind: "tick"})
		if ok, e := state("inventory-kube"); !ok {
			t.Fatalf("first run failed: %s", e)
		}
		edges := func() map[string]string {
			rows, _ := pool.Query(ctx, `select src, dst from knowledge.edges where rel = 'part_of' and by = 'producer:inventory-kube'`)
			defer rows.Close()
			m := map[string]string{}
			for rows.Next() {
				var s, d string
				rows.Scan(&s, &d)
				m[s] = d
			}
			return m
		}
		want := map[string]string{"system/kind-pw-sample-shop": "system/kind-pw-sample", "system/kind-pw-sample-shop-web": "system/kind-pw-sample-shop",
			"system/kind-pw-sample-shop-db": "system/kind-pw-sample-shop"}
		if got := edges(); len(got) != 3 || got["system/kind-pw-sample-shop"] != want["system/kind-pw-sample-shop"] ||
			got["system/kind-pw-sample-shop-web"] != want["system/kind-pw-sample-shop-web"] || got["system/kind-pw-sample-shop-db"] != want["system/kind-pw-sample-shop-db"] {
			t.Fatalf("part_of edges %v", got)
		}
		for id, kind := range map[string]string{"system/kind-pw-sample": "cluster", "system/kind-pw-sample-shop": "namespace", "system/kind-pw-sample-shop-web": "workload"} {
			if k := node(id).Fields["kind"]; k != kind {
				t.Fatalf("%s kind %v", id, k)
			}
		}
		if _, err := know.Get(ctx, pool, "system/kind-pw-sample-kube-system"); err == nil {
			t.Fatal("a kube-* namespace was inventoried")
		}
		kube(web)
		tick(t, l, flow.WatchTickIn{Name: "inventory-kube", Kind: "tick"})
		if got := edges(); len(got) != 2 || got["system/kind-pw-sample-shop-db"] != "" {
			t.Fatalf("after db is gone: %v", got)
		}
		node("system/kind-pw-sample-shop-db") // the node stays
	})
}
