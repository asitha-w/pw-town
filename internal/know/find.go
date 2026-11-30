package know

import (
	"context"
	_ "embed"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// FindThreshold is the fused score of a node ranked third in one list (1/63): below it a hit is
// noise. Every first hit of the test pairs (find_test.go) is above it and an unrelated query has
// none; an investigation takes the top 3 above it when an investigation names no node.
const FindThreshold = 1.0 / 63

//go:embed find.sql
var findSQL string

// Find ranks nodes for words by full text (nodes and their entries), fuzzy match on title, aliases
// and slug, and, when vec is given, nearness of the node's embedding, fused by reciprocal rank in
// one query. Without vec, or with no node embedded, it is words only.
func Find(ctx context.Context, pool *pgxpool.Pool, f client.KnowFind, vec []float32) ([]client.KnowHit, error) {
	if strings.TrimSpace(f.Q) == "" {
		return nil, fmt.Errorf("%w: find needs words", ErrInvalid)
	}
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 12
	}
	var v *string
	if len(vec) > 0 {
		s := make([]string, len(vec))
		for i, x := range vec {
			s[i] = strconv.FormatFloat(float64(x), 'g', -1, 32)
		}
		j := "[" + strings.Join(s, ",") + "]"
		v = &j
	}
	since, err := Since(f.Since)
	if err != nil {
		return nil, err
	}
	rows, _ := pool.Query(ctx, findSQL, f.Q, v, f.Type, f.Stage, f.Priority, f.Limit, since, f.Folded)
	hits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[client.KnowHit])
	if err != nil {
		return nil, fmt.Errorf("find %q: %w", f.Q, err)
	}
	return hits, nil
}

// Since reads a time window (24h, 7d, 30d; "" is any) as seconds.
func Since(s string) (float64, error) {
	if s == "" {
		return 0, nil
	}
	if d, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(d); err == nil && n > 0 {
			return float64(n) * 86400, nil
		}
	} else if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d.Seconds(), nil
	}
	return 0, fmt.Errorf("%w: since %q: a window like 24h, 7d or 30d", ErrInvalid, s)
}
