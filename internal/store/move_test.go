package store_test

import (
	"context"
	"testing"

	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

// oldCases puts town.cases and town.watch_state back in the shape they had before Cases were
// live or gone and seen: a state set partly by hand, cleared_at, closed_at and one open Case per key.
const oldCases = `
alter table town.cases drop constraint cases_key_key, drop constraint cases_work_check;
alter table town.cases rename column work to state;
alter table town.cases alter column state set default 'open';
update town.cases set state = 'open';
alter table town.cases add constraint cases_state_check check (state in ('open','investigating','waiting','answered','closed'));
alter table town.cases rename column gone_at to cleared_at;
alter table town.cases rename column seen_at to closed_at;
alter table town.cases rename column seen_by to closed_by;
create unique index cases_open on town.cases (key) where state <> 'closed';
alter table town.watch_state rename column live_cases to open_cases;`

// TestMoveCaseSeen: MoveCaseSeen moves a town of the old shape. Closed becomes
// seen, answered and open unseen; a Case is live when its key is still printed, else gone; the
// rows of one key fold into one Case with their history; a second run changes nothing.
func TestMoveCaseSeen(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if old, err := store.OldCaseShape(ctx, pool); err != nil || old {
		t.Fatalf("a new town has the old shape: %v %v", old, err)
	}
	if _, err := pool.Exec(ctx, oldCases); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
	insert into town.watch_state (name, version, last_run_at, open_cases) values ('w', 1, now() - interval '2 hours', 3);
	insert into town.cases (id, key, title, source, watch, state, answer, findings, first_seen_at, cleared_at, closed_at, closed_by) values
	  -- closed after the watch's last run, which printed it: live, seen
	  ('cs-a', 'w/a', 'a', 'watch', 'w', 'closed', null, 1, now() - interval '1 day', null, now() - interval '1 hour', 'session'),
	  -- closed before the last run, which did not open it again: gone, seen
	  ('cs-b', 'w/b', 'b', 'watch', 'w', 'closed', null, 1, now() - interval '1 day', null, now() - interval '3 hours', 'session'),
	  -- answered and still printed: live, unseen, the answer kept
	  ('cs-c', 'w/c', 'c', 'watch', 'w', 'answered', 'it was the cache', 2, now() - interval '1 day', null, null, null),
	  -- open but no longer printed: gone, unseen
	  ('cs-d', 'w/d', 'd', 'watch', 'w', 'open', null, 1, now() - interval '1 day', now() - interval '30 minutes', null, null),
	  -- closed, then printed again, which opened a second row: one Case, live, unseen, still investigating
	  ('cs-e1', 'w/e', 'e', 'watch', 'w', 'closed', null, 3, now() - interval '5 days', null, now() - interval '4 days', 'session'),
	  ('cs-e2', 'w/e', 'e', 'watch', 'w', 'investigating', null, 2, now() - interval '3 days', null, null, null),
	  -- an ask you closed: gone, seen
	  ('cs-f', 'ask/f', 'f', 'overseer', null, 'closed', 'yes', 0, now() - interval '1 day', null, now() - interval '20 hours', 'session'),
	  -- an ask with an answer you have not read: live, unseen
	  ('cs-g', 'ask/g', 'g', 'overseer', null, 'answered', 'no', 0, now() - interval '1 day', null, null, null);
	insert into town.investigations (id, case_id, started_by, goal, outcome) values ('ik-e1', 'cs-e1', 'watch:w', 'g', 'answered'),
	  ('ik-e2', 'cs-e2', 'watch:w', 'g', null);
	insert into town.inbox (id, wait_key, case_id, kind, addressee, subject, title, author)
	  values ('rq-e1', 'ik-e1:answer', 'cs-e1', 'answer', 'session', 'inv:ik-e1', 't', 'core');`); err != nil {
		t.Fatal(err)
	}
	if old, err := store.OldCaseShape(ctx, pool); err != nil || !old {
		t.Fatalf("the old shape is not seen: %v %v", old, err)
	}
	for range 2 { // the second run finds the new shape and leaves it
		if err := store.MoveCaseSeen(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	if old, _ := store.OldCaseShape(ctx, pool); old {
		t.Fatal("still the old shape after the move")
	}

	want := map[string]string{
		"cs-health": "live unseen idle", "cs-a": "live seen idle", "cs-b": "gone seen idle", "cs-c": "live unseen idle",
		"cs-d": "gone unseen idle", "cs-e2": "live unseen investigating", "cs-f": "gone seen idle", "cs-g": "live unseen idle",
	}
	rows, err := pool.Query(ctx, `select id, case when gone_at is null then 'live' else 'gone' end || ' ' ||
		case when seen_at is null then 'unseen' else 'seen' end || ' ' || work from town.cases`)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for rows.Next() {
		var id, s string
		rows.Scan(&id, &s)
		got[id] = s
	}
	rows.Close()
	if len(got) != len(want) {
		t.Errorf("cases %v, want %v", got, want)
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s: %q, want %q", id, got[id], w)
		}
	}

	var answer string
	var findings, invs, rqs, live int
	pool.QueryRow(ctx, `select answer from town.cases where id = 'cs-c'`).Scan(&answer)
	pool.QueryRow(ctx, `select findings from town.cases where id = 'cs-e2'`).Scan(&findings)
	pool.QueryRow(ctx, `select count(*) from town.investigations where case_id = 'cs-e2'`).Scan(&invs)
	pool.QueryRow(ctx, `select count(*) from town.inbox where case_id = 'cs-e2'`).Scan(&rqs)
	pool.QueryRow(ctx, `select live_cases from town.watch_state where name = 'w'`).Scan(&live)
	if answer != "it was the cache" || findings != 5 || invs != 2 || rqs != 1 || live != 3 {
		t.Errorf("answer %q, folded Case: %d findings, %d investigations, %d inbox rows; live_cases %d", answer, findings, invs, rqs, live)
	}
	// the new shape holds: one Case per key, and no column of the old one is left
	if _, err := pool.Exec(ctx, `insert into town.cases (id, key, title, source) values ('cs-x', 'w/e', 'x', 'watch')`); err == nil {
		t.Error("a second Case for one key was let in")
	}
	var old int
	pool.QueryRow(ctx, `select count(*) from information_schema.columns where table_schema = 'town'
		and ((table_name = 'cases' and column_name in ('state', 'cleared_at', 'closed_at', 'closed_by'))
		  or (table_name = 'watch_state' and column_name = 'open_cases'))`).Scan(&old)
	if old != 0 {
		t.Errorf("%d columns of the old shape left", old)
	}
}
