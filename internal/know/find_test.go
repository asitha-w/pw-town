package know

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// exampleBundle loads the example bundle (testdata/bundle) as pw know import does:
// nodes with the fields a human may write, then edges and entries.
func exampleBundle(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	files, _ := filepath.Glob("testdata/bundle/*/*.md")
	var ps []*File
	for _, f := range files {
		b, _ := os.ReadFile(f)
		p, err := ParseNode(strings.TrimSuffix(filepath.Base(f), ".md"), b)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"gh_state", "gh_updated", "last_actor"} {
			delete(p.Fields, k) // the sweep's
		}
		_, slug, _ := strings.Cut(p.ID, "/")
		if _, err := Create(ctx, pool, Human, client.KnowNew{Type: p.Type, Slug: slug, Title: p.Title, State: p.State, Fields: p.Fields}); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	for _, p := range ps {
		for _, e := range p.Edges {
			if _, err := Link(ctx, pool, Human, e, true); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range p.Entries {
			if _, err := AddEntry(ctx, pool, Human, p.ID, e.KnowEntryIn); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// FindThreshold's pairs: each query ranks its node first, words only (no embeddings).
var findPairs = []struct{ q, want string }{
	{"client retry creates a second order", "work/product-431"},
	{"idempotency key", "work/product-431"},
	{"kubernetes upgrade", "work/platform-362"},
	{"k8s", "system/cluster"},
	{"vpn certificate rotation", "work/platform-408"},
	{"audit evidence", "work/compliance-377"},
	{"pricing prototype", "work/product-419"},
	{"penetration test", "work/platform-422"},
	{"vault", "system/secrets"},
	{"checkout", "system/order-api"},
	{"Sindre", "person/sindre"},
	{"metering model", "work/product-419"},
	// typos still find the title, alias or slug
	{"kubernets upgrade", "work/platform-362"},
	{"penetraton test", "work/platform-422"},
	{"chekout", "system/order-api"},
}

func TestFindRanksTheRightNodeFirst(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	exampleBundle(t, pool)
	for _, p := range findPairs {
		hits, err := Find(ctx, pool, client.KnowFind{Q: p.q})
		if err != nil {
			t.Fatal(err)
		}
		if len(hits) == 0 || hits[0].ID != p.want {
			var got []string
			for _, h := range hits {
				got = append(got, h.ID)
			}
			t.Errorf("find %q: %v; want %s first", p.q, got, p.want)
		} else if hits[0].Score < FindThreshold {
			t.Errorf("find %q: %s scores %.4f, under the threshold %.4f", p.q, p.want, hits[0].Score, FindThreshold)
		} else {
			t.Logf("find %q: %s %.4f (next %v)", p.q, hits[0].ID, hits[0].Score, hits[1:min(3, len(hits))])
		}
	}
}

// Filters narrow, an unrelated query finds nothing above the threshold, and words an agent or a
// person may type (quotes, operators, punctuation, only stop words) never break the query.
func TestFindFiltersAndOddWords(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	exampleBundle(t, pool)
	ids := func(f client.KnowFind) []string {
		t.Helper()
		hits, err := Find(ctx, pool, f)
		if err != nil {
			t.Fatalf("find %+v: %v", f, err)
		}
		var out []string
		for _, h := range hits {
			out = append(out, h.ID)
		}
		return out
	}
	if got := ids(client.KnowFind{Q: "order", Type: "system"}); len(got) == 0 || got[0] != "system/order-api" || slices.ContainsFunc(got, func(id string) bool { return !strings.HasPrefix(id, "system/") }) {
		t.Errorf("order, systems only: %v", got)
	}
	if got := ids(client.KnowFind{Q: "edge sso vpn upgrade", Stage: "blocked"}); !slices.Equal(got, []string{"work/platform-408"}) {
		t.Errorf("stage blocked: %v", got)
	}
	if got := ids(client.KnowFind{Q: "edge", Limit: 2}); len(got) != 2 {
		t.Errorf("limit 2: %v", got)
	}
	hits, err := Find(ctx, pool, client.KnowFind{Q: "banana smoothie recipe"})
	if err != nil || len(hits) > 0 && hits[0].Score >= FindThreshold {
		t.Errorf("an unrelated query: %+v %v; want nothing above the threshold", hits, err)
	}
	for _, q := range []string{`"second order" -retry`, `order-api's 429s: (a|b) & !c <-> d`, "the and of", `'; drop table knowledge.nodes; --`, "日本語 ✓"} {
		if _, err := Find(ctx, pool, client.KnowFind{Q: q}); err != nil {
			t.Errorf("find %q: %v", q, err)
		}
	}
	// B5: -word is no negation once the words are ORed, or it matches every node without the word.
	if got := ids(client.KnowFind{Q: "-vault"}); slices.Contains(got, "work/product-431") || len(got) == 0 || got[0] != "system/secrets" {
		t.Errorf("-vault: %v", got)
	}
	if _, err := Find(ctx, pool, client.KnowFind{Q: "  "}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no words: %v", err)
	}
}

// Carried Works and systems as a town holds them: a question that shares only common words (the,
// is, on, what) with a node's title finds nothing above the threshold, and an identifier still
// finds its node first (kube-dev2, a pull request number).
func TestFindIgnoresCommonWords(t *testing.T) {
	t.Parallel()
	pool, ctx := db(t), context.Background()
	for _, n := range []client.KnowNew{
		{Type: "work", Slug: "tp-6nh9z8", Title: "What is the state of the deployments on the other cluster?", Fields: map[string]any{"stage": "done"}},
		{Type: "work", Slug: "work-1", Title: "Is the sample run done", Fields: map[string]any{"stage": "done"}},
		{Type: "work", Slug: "infra-41", Title: "Bump the chart in example/infra#41", Fields: map[string]any{"stage": "active"}},
		{Type: "system", Slug: "kube-dev2", Title: "kube-dev2"},
		{Type: "system", Slug: "edge", Title: "edge"},
	} {
		if _, err := Create(ctx, pool, Human, n); err != nil {
			t.Fatal(err)
		}
	}
	for q, want := range map[string]string{"why are the pods in namespace shop not ready": "", "what is it doing": "",
		"is kube-dev2 up": "system/kube-dev2", "where is 41 at": "work/infra-41"} {
		hits, err := Find(ctx, pool, client.KnowFind{Q: q})
		if err != nil {
			t.Fatal(err)
		}
		var above []string
		for _, h := range hits {
			if h.Score > FindThreshold {
				above = append(above, h.ID)
			}
		}
		if want == "" && len(above) > 0 || want != "" && (len(above) == 0 || above[0] != want) {
			t.Errorf("find %q: above the threshold %v; want %q first", q, above, want)
		}
	}
}
