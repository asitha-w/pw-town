package store_test

import (
	"context"
	"encoding/base64"
	"testing"

	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/store/storetest"
)

// oldThreads puts a new town back in the shape it had while threads were called Cases: town.cases,
// case_id columns, cs- ids and the names Postgres gave their constraints, indexes and trigger.
const oldThreads = `
alter table town.investigations drop constraint investigations_thread_id_fkey;
alter table town.inbox drop constraint inbox_thread_id_fkey;
alter table town.threads rename to cases;
alter table town.cases rename constraint threads_pkey to cases_pkey;
alter table town.cases rename constraint threads_key_key to cases_key_key;
alter table town.cases rename constraint threads_source_check to cases_source_check;
alter table town.cases rename constraint threads_work_check to cases_work_check;
alter index town.threads_recent rename to cases_recent;
alter trigger threads_changed on town.cases rename to cases_changed;
alter table town.investigations rename column thread_id to case_id;
alter table town.inbox rename column thread_id to case_id;
alter table town.usage rename column thread_id to case_id;
alter table town.telemetry rename column thread_id to case_id;
alter table town.watch_state rename column live_threads to live_cases;
alter table town.cases drop column theme, drop column theme_by;
alter table town.inbox drop constraint inbox_kind_check;
alter table town.inbox add constraint inbox_kind_check check (kind in ('plan','answer','question','runner','approval','advice','tell'));
update town.cases set id = 'cs-health' where id = 'th-health';
alter table town.investigations add constraint investigations_case_id_fkey foreign key (case_id) references town.cases;
alter table town.inbox add constraint inbox_case_id_fkey foreign key (case_id) references town.cases;`

// shape is the town schema as one text: columns, constraints, indexes and triggers, by name.
const shape = `select string_agg(x, E'\n' order by x) from (
	select 'col ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '')
		from information_schema.columns where table_schema = 'town'
	union all select 'con ' || conrelid::regclass || ' ' || conname || ' ' || pg_get_constraintdef(oid)
		from pg_constraint where connamespace = 'town'::regnamespace
	union all select 'idx ' || indexdef from pg_indexes where schemaname = 'town'
	union all select 'trg ' || tgrelid::regclass || ' ' || tgname from pg_trigger
		where not tgisinternal and tgrelid::regclass::text like 'town.%') s(x)`

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// TestMoveThreads: MoveThreads moves a town of the old shape to the schema of a new one, with its
// ids, Town knowledge, inbox commands, watch definitions and DBOS's record; a second run changes nothing.
func TestMoveThreads(t *testing.T) {
	t.Parallel()
	pool, _ := storetest.New(t)
	ctx := context.Background()
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var fresh string
	if err := pool.QueryRow(ctx, shape).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if old, err := store.OldThreadShape(ctx, pool); err != nil || old {
		t.Fatalf("a new town has the old shape: %v %v", old, err)
	}
	if _, err := pool.Exec(ctx, oldThreads); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
	insert into town.cases (id, key, title, source, watch, nodes) values ('cs-a', 'https://github.com/acme/k8s-app-billing-configurations/pull/2083', 'a', 'watch', 'w', '{work/cs-a,system/shop}'),
	  ('cs-b', 'disk/vol-1', 'Volume data-1 is 91% full', 'watch', 'disk-filling', '{}'), ('cs-c', 'ask/c', 'Volume data-1 is 91% full', 'overseer', null, '{}'),
	  ('cs-d', 'ask/d', 'Volume data-1 is 91% full', 'overseer', null, '{}');
	insert into town.investigations (id, case_id, started_by, goal, nodes) values ('ik-a', 'cs-a', 'watch:w', 'g', '{work/cs-a}');
	insert into town.inbox (id, wait_key, case_id, kind, addressee, subject, title, author, command)
	  values ('rq-a', 'ik-a:answer', 'cs-a', 'answer', 'session', 'inv:ik-a', 't', 'core', 'pw case seen cs-a');
	insert into town.inbox (id, wait_key, case_id, kind, addressee, subject, title, author, body, state, wf_id, message) values
	  ('rq-p', 'ik-a:plan:1', 'cs-a', 'plan', 'session', 'inv:ik-a', 'Investigation ik-a needs a plan', 'core', '', 'open', 'ik-a', 'plan'),
	  ('rq-m', 'notice:cs-a:mergeable', 'cs-a', 'answer', 'session', 'notice:w', 'Watch w has something ready for you', 'core',
	    'PR 12 is mergeable: https://example.com/shop/pull/12', 'open', null, null),
	  ('rq-d', 'backoff:w:1', 'cs-health', 'advice', 'session', 'def:w', 'Watch w needs a look', 'core', '3 failed runs', 'open', null, null),
	  ('rq-o', 'ik-o:answer', 'cs-a', 'answer', 'session', 'inv:ik-o', 'Investigation ik-o has an answer', 'core', 'old', 'replied', null, null);
	insert into town.usage (who, ref, case_id, model, cost_usd) values ('worker', 'ik-a.A.1', 'cs-a', 'haiku', 0.1);
	insert into town.telemetry (kind, name, case_id, run, measures) values ('unit', 'cases', 'cs-a', 'wf', '{"cases": 2}');
	insert into town.defs (kind, name, version, body, header, state, proposed_by)
	  values ('watch', 'w', 1, E'#!/bin/sh\n# output: cases\n', '{"output": "cases"}', 'active', 'session');
	insert into knowledge.types (name, schema) values ('work', '{}'), ('system', '{}');
	insert into knowledge.nodes (id, type, title, updated_by) values ('work/cs-a', 'work', 'a', 'human'), ('system/shop', 'system', 's', 'human');
	insert into knowledge.entries (node_id, section, text, by, key) values ('work/cs-a', 'log', 'closed', 'core', 'case:cs-a:closed');
	insert into knowledge.edges (src, rel, dst, by) values ('work/cs-a', 'about', 'system/shop', 'core');
	create schema dbos;
	create table dbos.workflow_status (workflow_uuid text primary key, attributes jsonb);
	create table dbos.workflow_input (workflow_uuid text primary key, inputs text);
	create table dbos.workflow_output (workflow_uuid text primary key, output text);
	create table dbos.operation_outputs (workflow_uuid text, output text);
	create table dbos.notifications (message text);
	create table dbos.workflow_events (value text);
	insert into dbos.workflow_status values ('ik-a', '{"kind": "work", "case": "cs-a"}'), ('x', '{"kind": "upkeep"}');`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ sql, arg string }{
		{`insert into dbos.workflow_input values ('ik-a', $1)`, b64(`{"id":"ik-a","case":"cs-a"}`)},
		{`insert into dbos.workflow_input values ('x', $1)`, "__DBOS_NIL"},
		{`insert into dbos.operation_outputs values ('ik-a', $1)`, b64(`{"cases":[{"case_id":"cs-a","nodes":["work/cs-a"]}]}`)},
		{`insert into dbos.operation_outputs values ('ik-a', $1)`, "not base64 at all"},
	} {
		if _, err := pool.Exec(ctx, q.sql, q.arg); err != nil {
			t.Fatal(err)
		}
	}
	if old, err := store.OldThreadShape(ctx, pool); err != nil || !old {
		t.Fatalf("the old shape is not seen: %v %v", old, err)
	}
	for range 2 { // the second run finds the new shape and leaves it
		if err := store.MoveThreads(ctx, pool); err != nil {
			t.Fatal(err)
		}
	}
	var moved string
	pool.QueryRow(ctx, shape).Scan(&moved)
	if moved != fresh {
		t.Errorf("moved schema differs from a new town's:\n%s\n---- new:\n%s", moved, fresh)
	}

	got := map[string]string{}
	for name, q := range map[string]string{
		"thread":    `select id || ' ' || array_to_string(nodes, ',') from town.threads where key like 'https:%'`,
		"names":     `select string_agg(id, ' ' order by id) from town.threads where key not like 'https:%' and not standing`,
		"health":    `select id || ' ' || theme || ' ' || theme_by from town.threads where key = 'town/health'`,
		"inv":       `select thread_id || ' ' || array_to_string(nodes, ',') from town.investigations`,
		"inbox":     `select thread_id || ' ' || command from town.inbox where id = 'rq-a'`,
		"kinds":     `select string_agg(id || ' ' || kind || ' ' || state || ' ' || title, ' | ' order by id) from town.inbox`,
		"usage":     `select thread_id from town.usage`,
		"telemetry": `select thread_id || ' ' || name || ' ' || measures::text from town.telemetry`,
		"def":       `select header->>'output' || ' ' || (body like '%# output: threads%') from town.defs`,
		"node":      `select string_agg(id, ',' order by id) from knowledge.nodes`,
		"entry":     `select node_id || ' ' || key from knowledge.entries`,
		"edge":      `select src || ' ' || dst from knowledge.edges`,
		"attrs":     `select attributes::text from dbos.workflow_status where workflow_uuid = 'ik-a'`,
		"input":     `select convert_from(decode(inputs, 'base64'), 'UTF8') from dbos.workflow_input where workflow_uuid = 'ik-a'`,
		"nil":       `select inputs from dbos.workflow_input where workflow_uuid = 'x'`,
		"outputs":   `select string_agg(output, ' | ' order by output) from dbos.operation_outputs`,
	} {
		var s string
		if err := pool.QueryRow(ctx, q).Scan(&s); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got[name] = s
	}
	want := map[string]string{
		"thread": "th-billing-2083 work/th-billing-2083,system/shop", "health": "th-health Town town", "inv": "th-billing-2083 work/th-billing-2083",
		"inbox": "th-billing-2083 pw thread seen th-billing-2083",
		"kinds": "direction-billing-2083 direction open Direction: investigation ik-a needs a plan | " +
			"merge-billing-2083 merge open Merge: watch w has a pull request for you | rq-a direction withdrawn t | " +
			"rq-d direction withdrawn Watch w needs a look | rq-o direction replied Investigation ik-o has an answer",
		"names": "th-" + inbox.ThreadName("disk/vol-1", "Volume data-1 is 91% full", "disk-filling") + " th-" +
			inbox.ThreadName("ask/c", "Volume data-1 is 91% full", "") + " th-" + inbox.ThreadName("ask/d", "Volume data-1 is 91% full", "") + "-2", "usage": "th-billing-2083", "telemetry": `th-billing-2083 threads {"threads": 2}`,
		"def": "threads true", "node": "system/shop,work/th-billing-2083", "entry": "work/th-billing-2083 thread:th-billing-2083:closed",
		"edge": "work/th-billing-2083 system/shop", "attrs": `{"kind": "work", "thread": "th-billing-2083"}`,
		"input": `{"id":"ik-a","thread":"th-billing-2083"}`, "nil": "__DBOS_NIL",
		"outputs": b64(`{"threads":[{"thread_id":"th-billing-2083","nodes":["work/th-billing-2083"]}]}`) + " | not base64 at all",
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %q, want %q", k, got[k], w)
		}
	}
}
