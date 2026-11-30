package know

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/runes"
)

// DescribeCap is the most characters describe prints for one node (~500 tokens, one screen).
const DescribeCap = 2000

// Describe is one screen about a node: its state, stage, priority and other fields, its links in
// both directions grouped by relation, the last 5 decisions, the last 10 context lines and the
// last 10 log lines. Text is that screen, at most DescribeCap characters.
func Describe(ctx context.Context, pool *pgxpool.Pool, ref string) (*client.KnowDescribe, error) {
	n, err := Get(ctx, pool, ref)
	if err != nil {
		return nil, err
	}
	d := &client.KnowDescribe{Node: *n, Out: map[string][]string{}, In: map[string][]string{}}
	// in the order they were made, which is the order import keeps and export writes
	rows, err := pool.Query(ctx, `SELECT true, rel, dst, at FROM knowledge.edges WHERE src = $1
		UNION ALL SELECT false, rel, src, at FROM knowledge.edges WHERE dst = $1 ORDER BY 2, 4, 3`, n.ID)
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", n.ID, err)
	}
	type edge struct {
		Out        bool
		Rel, Other string
		At         time.Time
	}
	es, err := pgx.CollectRows(rows, pgx.RowToStructByPos[edge]) // closes rows on every path
	if err != nil {
		return nil, fmt.Errorf("describe %s: %w", n.ID, err)
	}
	for _, e := range es {
		m := d.In
		if e.Out {
			m = d.Out
		}
		m[e.Rel] = append(m[e.Rel], e.Other)
	}
	for _, s := range []struct {
		dst     *[]client.KnowEntry
		section string
		n       int
	}{{&d.Decisions, "decision", 5}, {&d.Context, "context", 10}, {&d.Log, "log", 10}} {
		if *s.dst, err = Entries(ctx, pool, n.ID, s.section, s.n); err != nil {
			return nil, err
		}
	}
	d.Text = render(d)
	return d, nil
}

func render(d *client.KnowDescribe) string {
	n := d.Node
	var b strings.Builder
	head := []string{n.ID}
	if s, ok := n.Fields["stage"]; ok {
		head = append(head, fmt.Sprint(s))
	}
	if p, ok := n.Fields["priority"]; ok {
		head = append(head, fmt.Sprintf("P%v (by %v)", p, n.Fields["priority_by"]))
	}
	head = append(head, fmt.Sprintf("v%d, updated %s by %s", n.Version, n.UpdatedAt.UTC().Format("2006-01-02"), n.UpdatedBy))
	fmt.Fprintf(&b, "%s\n%s\nstate: %s\n", strings.Join(head, " · "), line(n.Title, 120), line(n.State, 300))
	var fields []string
	for _, k := range slices.Sorted(maps.Keys(n.Fields)) {
		if k != "stage" && k != "priority" && k != "priority_by" {
			v, _ := json.Marshal(n.Fields[k])
			fields = append(fields, k+"="+line(strings.Trim(string(v), `"`), 80))
		}
	}
	if len(fields) > 0 {
		fmt.Fprintf(&b, "fields: %s\n", strings.Join(fields, " · "))
	}
	for _, l := range []struct {
		arrow string
		m     map[string][]string
	}{{"->", d.Out}, {"<-", d.In}} {
		for _, rel := range slices.Sorted(maps.Keys(l.m)) {
			fmt.Fprintf(&b, "%s %s (%d) %s\n", l.arrow, rel, len(l.m[rel]), runes.Cut(strings.Join(l.m[rel], ", "), 200, "…"))
		}
	}
	for _, s := range []struct {
		name string
		es   []client.KnowEntry
	}{{"decisions", d.Decisions}, {"context", d.Context}, {"log", d.Log}} {
		if len(s.es) > 0 {
			fmt.Fprintf(&b, "%s:\n", s.name)
		}
		for _, e := range s.es {
			ref := ""
			if e.Ref != "" {
				ref = " -> " + line(e.Ref, 100)
			}
			fmt.Fprintf(&b, "- %s [%s] %s%s\n", e.At.UTC().Format("2006-01-02"), e.By, line(e.Text, 160), ref)
		}
	}
	tail := fmt.Sprintf("… (cut at %d characters: pw know logs %s)\n", DescribeCap, n.ID)
	return runes.Cut(b.String(), DescribeCap-len(tail), tail)
}

// line shows text a person or an agent wrote on one line: newlines and other control characters
// (terminal escapes among them) are escaped, and it is cut at n characters.
func line(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return runes.Cut(b.String(), n, "…")
}
