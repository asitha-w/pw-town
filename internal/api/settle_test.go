package api

import (
	"context"
	"strings"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
)

// TestSettleThreads: a Thread is kept while it is work and let go once it is not. Gone and seen for
// longer than the grace, or yours and seen that long: its rows go and a closing line stays on its
// knowledge node. Not seen, gone within the grace, still live, waiting on a later look or with an
// open inbox item: it stays. Spend keeps its rows, and a second run finds nothing.
func TestSettleThreads(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	db := l.srv.Pool
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into town.threads (id, key, title, source, watch, gone_at, seen_at) values
		('th-done', 'https://example.test/pull/1', 'A pull request', 'watch', 'w1', now() - interval '2 days', now() - interval '2 days'),
		('th-bare', 'k/bare', 'A finding with no work', 'watch', 'w1', now() - interval '2 days', now() - interval '2 days'),
		('th-unseen', 'k/unseen', 'Gone, not read', 'watch', 'w1', now() - interval '2 days', null),
		('th-fresh', 'k/fresh', 'Gone an hour ago', 'watch', 'w1', now() - interval '1 hour', now()),
		('th-live', 'k/live', 'Still there', 'watch', 'w1', null, now() - interval '2 days'),
		('th-later', 'k/later', 'A later look is due', 'watch', 'w1', now() - interval '2 days', now() - interval '2 days'),
		('th-open', 'k/open', 'An item waits', 'watch', 'w1', now() - interval '2 days', now() - interval '2 days'),
		('th-ask', 'ask/ask', 'A question of yours', 'overseer', null, null, now() - interval '2 days'),
		('th-asknew', 'ask/asknew', 'A question read today', 'overseer', null, null, now())`)
	exec(`insert into town.investigations (id, thread_id, started_by, goal, outcome, stop_reason, answer, closed_at) values
		('ikdone', 'th-done', 'watch:w1', 'g', 'answered', null, 'the answer', now()), ('iklater', 'th-later', 'watch:w1', 'g', 'stopped', 'later', null, now()),
		('ikask', 'th-ask', 'overseer', 'g', 'answered', null, 'yes', now()), ('ikasknew', 'th-asknew', 'overseer', 'g', 'answered', null, 'yes', now())`)
	exec(`insert into town.plans (investigation, version, body, written_by) values ('ikdone', 1, '{}', 'mayor')`)
	exec(`insert into town.tasks (id, kind, investigation, queue, token_hash, state, expires_at) values ('ikdone.A.1', 'step', 'ikdone', 'q', 'h', 'done', now()),
		('w-run', 'watch', null, 'q', 'h2', 'done', now())`)
	exec(`insert into town.record (kind, name, run, labels) values ('call', 'step', 'ikdone.A.1', '{"call": "call-1"}'),
		('call', 'watch', 'w-run', '{"call": "call-2"}')`)
	exec(`insert into town.record (kind, name, work, run, labels, measures) values ('cost', 'worker', 'th-done', 'ikdone.A.1', '{"investigation": "ikdone"}', '{"cost_usd": 1.25}')`)
	exec(`insert into town.inbox (id, wait_key, thread_id, kind, addressee, subject, title, author, state) values
		('item-done', 'k1', 'th-done', 'direction', 'session', 'inv:ikdone', 't', 'core', 'replied'), ('item-open', 'k2', 'th-open', 'direction', 'session', 'town', 't', 'core', 'open')`)

	n, err := l.srv.Core.SettleThreads(ctx, flow.ThreadGrace)
	if err != nil || n != 3 {
		t.Fatalf("let go of %d: %v", n, err)
	}
	var left, rest string
	db.QueryRow(ctx, `select string_agg(id, ' ' order by id) from town.threads where not standing`).Scan(&left)
	if left != "th-asknew th-fresh th-later th-live th-open th-unseen" {
		t.Fatalf("left %s", left)
	}
	db.QueryRow(ctx, `select concat_ws(' ', (select count(*) from town.investigations), (select count(*) from town.plans), (select string_agg(id, ',' order by id) from town.tasks),
		(select string_agg(labels->>'call', ',' order by id) from town.record where kind = 'call'),
		(select string_agg(ref, ',' order by ref) from town.enums where set = 'id' and ref in ('ikdone', 'ikdone.A.1', 'w-run', 'iklater')),
		(select string_agg(id, ',') from town.inbox where id ~ '^item-(done|open)$'), (select sum((measures->>'cost_usd')::float8) from town.record where kind = 'cost'))`).Scan(&rest)
	if rest != "2 0 w-run call-1,call-2 iklater,w-run item-open 1.25" { // the records stay: they are what happened
		t.Fatalf("what hangs off the Threads: %s", rest)
	}
	var line string
	var bare int
	db.QueryRow(ctx, `select e.text from knowledge.entries e where e.node_id = 'work/th-done' and e.text like 'thread closed:%'`).Scan(&line)
	db.QueryRow(ctx, `select count(*) from knowledge.nodes where id = 'work/th-bare'`).Scan(&bare)
	if !strings.Contains(line, "https://example.test/pull/1 (from watch w1)") || !strings.Contains(line, "1 investigation(s), $1.25") || bare != 0 {
		t.Fatalf("closing line %q; nodes for a Thread with no work: %d", line, bare)
	}
	if n, err := l.srv.Core.SettleThreads(ctx, flow.ThreadGrace); err != nil || n != 0 {
		t.Fatalf("second run let go of %d: %v", n, err)
	}
}
