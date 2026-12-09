package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/town"
)

// unitRecords counts a run's town.telemetry records by unit, and fails on two records of one unit
// run (the same unit over the same steps) or on a record that is not the run's.
func unitRecords(t *testing.T, pool *pgxpool.Pool, run, threadID, wf string) map[string]int {
	t.Helper()
	ctx := context.Background()
	var twice int
	pool.QueryRow(ctx, `select count(*) from (select 1 from town.telemetry where run = $1
		group by name, measures->>'steps_from' having count(*) > 1) d`, run).Scan(&twice)
	if twice > 0 {
		t.Fatalf("%d units of %s have more than one record", twice, run)
	}
	rows, err := pool.Query(ctx, `select name, kind, coalesce(thread_id, ''), labels->>'workflow' from town.telemetry where run = $1`, run)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]int{}
	for rows.Next() {
		var name, kind, c, w string
		if err := rows.Scan(&name, &kind, &c, &w); err != nil {
			t.Fatal(err)
		}
		if kind != flow.TelemetryUnit || c != threadID || w != wf {
			t.Fatalf("record %s of %s: kind %q, thread %q, workflow %q; want %q, %q, %q", name, run, kind, c, w, flow.TelemetryUnit, threadID, wf)
		}
		got[name]++
	}
	return got
}

func sameCounts(t *testing.T, what string, got, want map[string]int) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: records %v, want %v", what, got, want)
	}
}

// TestTelemetryReplay: the core dies inside a unit, after the round's agent ended and before the
// round's record; a new core replays the investigation, and every unit, those finished before the
// death too, leaves exactly one record.
func TestTelemetryReplay(t *testing.T) {
	l := startLiveTown(t, func(c *town.Config) { c.Agents["reader"] = town.Agent{Model: "haiku"} })
	ctx := context.Background()
	fs := startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "agent": "reader", "prompt": "look"}]}}`)}
		case in.Role == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "found it", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("seen", 0.9)
	})
	reached := make(chan struct{})
	l.srv.Core.Hook = func(p string) {
		if p == "unit:"+flow.UnitRounds {
			close(reached)
			select {} // the core dies here
		}
	}
	threadID, id := openThread(t, l, "shop/telemetry")
	select {
	case <-reached:
	case <-time.After(90 * time.Second):
		t.Fatal("never reached the end of the round")
	}
	l.stop()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	if out := awaitInvestigation(t, s2.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
	if tw := fs.twice(); len(tw) > 0 {
		t.Fatalf("steps ran twice: %v", tw)
	}
	// the plan turn and the judge turn, each with its agent; A's agent; the plan stored once; the
	// nodes loaded and the answer written to them
	sameCounts(t, "investigation", unitRecords(t, s2.Pool, id, threadID, flow.WfWork), map[string]int{flow.UnitRoute: 1, flow.UnitPlaybook: 1,
		flow.UnitJudge: 2, flow.UnitAgent: 3, flow.UnitRecord: 1, flow.UnitKnow: 2, flow.UnitRounds: 1, flow.UnitAnswer: 1})
	var waited, ran *float64
	var runner, role, profile, step string
	s2.Pool.QueryRow(ctx, `select (measures->>'waited_ms')::float8, (measures->>'ran_ms')::float8, labels->>'runner', labels->>'role',
		labels->>'profile', labels->>'step' from town.telemetry where run = $1 and name = $2 and labels->>'role' = 'worker'`, id, flow.UnitAgent).Scan(&waited, &ran, &runner, &role, &profile, &step)
	if waited == nil || ran == nil || runner != "fake-steps" || role != "worker" || profile != "reader" || step != "A" {
		t.Fatalf("A's record: waited %v, ran %v, runner %q, role %q, profile %q, step %q", waited, ran, runner, role, profile, step)
	}
	var mayorProfile, mayorStep *string
	s2.Pool.QueryRow(ctx, `select labels->>'profile', labels->>'step' from town.telemetry where run = $1 and name = $2 and labels->>'role' = 'mayor' limit 1`,
		id, flow.UnitAgent).Scan(&mayorProfile, &mayorStep)
	if mayorProfile == nil || *mayorProfile != "mayor" || mayorStep != nil {
		t.Fatalf("a Mayor turn's agent record: profile %v, step %v", mayorProfile, mayorStep)
	}
}

// TestTelemetryWatchTick: a watch's schedule fires and starts its probe, which runs the script; intake opens a Thread
// and starts the responder, which answers. Every workflow of the chain carries its kind and Thread,
// and each leaves its records, none with a word of the finding or the prompt.
func TestTelemetryWatchTick(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		if in.Role == "mayor" {
			return result(map[string]any{"verdict": "answer", "answer": "the pod was rescheduled", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("rescheduled at noon", 0.9)
	})
	out := filepath.Join(t.TempDir(), "out")
	os.WriteFile(out, []byte(`{"key": "shop/zebra", "summary": "zebra crash loops"}`+"\n"), 0o644)
	addWatch(t, l, "zoo", 1, "active", fmt.Sprintf("#!/bin/sh\n# pw-watch: zoo\n# every: 1m\n# respond: \"Find why the zebra fell.\"\ncat %s\n", out))
	if err := l.srv.Core.SyncSchedules(ctx); err != nil {
		t.Fatal(err)
	}
	d := l.srv.Core.F.Ctx
	h, err := dbos.TriggerSchedule[string](d, flow.WatchSchedule("zoo"))
	if err != nil {
		t.Fatal(err)
	}
	script, err := h.GetResult(dbos.WithHandleTimeout(90 * time.Second))
	if err != nil || script == "" {
		t.Fatalf("tick: %q %v", script, err)
	}
	var threadID, inv string
	l.srv.Pool.QueryRow(ctx, `select c.id, i.id from town.threads c join town.investigations i on i.thread_id = c.id where c.key = 'shop/zebra'`).Scan(&threadID, &inv)
	if inv == "" {
		t.Fatal("the tick opened no investigation")
	}
	if o := awaitInvestigation(t, d, inv); o.Outcome != "answered" {
		t.Fatalf("outcome %+v", o)
	}

	own := flow.WatchThread("zoo")
	intake, probe := script+".apply", h.GetWorkflowID()+".probe"
	agents, err := dbos.ListWorkflows(d, dbos.WithFilterParentWorkflowID(inv), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
	if err != nil || len(agents) != 2 { // the responder's step and the judge's turn
		t.Fatalf("agents of %s: %d %v", inv, len(agents), err)
	}
	for id, want := range map[string][2]string{h.GetWorkflowID(): {flow.WfSchedule, own}, probe: {flow.WfProbe, own}, script: {flow.WfScript, own},
		intake: {flow.WfIntake, own}, inv: {flow.WfWork, threadID}, agents[0].ID: {flow.WfAgent, threadID}, agents[1].ID: {flow.WfAgent, threadID}} {
		ws, err := dbos.ListWorkflows(d, dbos.WithFilterWorkflowIDs(id), dbos.WithFilterLoadInput(false), dbos.WithFilterLoadOutput(false))
		if err != nil || len(ws) != 1 {
			t.Fatalf("workflow %s: %v", id, err)
		}
		if ws[0].Name != want[0] || ws[0].Attributes["kind"] != want[0] || ws[0].Attributes["thread"] != want[1] {
			t.Fatalf("workflow %s: name %q, attributes %v; want kind and name %q, thread %q", id, ws[0].Name, ws[0].Attributes, want[0], want[1])
		}
	}

	sameCounts(t, "schedule", unitRecords(t, l.srv.Pool, h.GetWorkflowID(), own, flow.WfSchedule), map[string]int{flow.UnitFire: 1})
	var target, fired string
	var late *float64
	l.srv.Pool.QueryRow(ctx, `select labels->>'target', labels->>'watch', (measures->>'late_ms')::float8 from town.telemetry where run = $1`,
		h.GetWorkflowID()).Scan(&target, &fired, &late)
	if target != flow.WfProbe || fired != "zoo" || late == nil {
		t.Fatalf("fire record: target %q, watch %q, late %v", target, fired, late)
	}
	sameCounts(t, "probe", unitRecords(t, l.srv.Pool, probe, own, flow.WfProbe), map[string]int{flow.UnitScript: 1})
	sameCounts(t, "intake", unitRecords(t, l.srv.Pool, intake, own, flow.WfIntake), map[string]int{flow.UnitThreads: 1})
	sameCounts(t, "work", unitRecords(t, l.srv.Pool, inv, threadID, flow.WfWork), map[string]int{flow.UnitRoute: 1, flow.UnitPlaybook: 1,
		flow.UnitRecord: 1, flow.UnitKnow: 2, flow.UnitRounds: 1, flow.UnitAgent: 2, flow.UnitJudge: 1, flow.UnitAnswer: 1})
	var outcome, runner, watchLabel string
	var opened float64
	l.srv.Pool.QueryRow(ctx, `select s.labels->>'outcome', s.labels->>'runner', s.labels->>'watch', (c.measures->>'new')::float8
		from town.telemetry s, town.telemetry c where s.run = $1 and c.run = $2`, probe, intake).Scan(&outcome, &runner, &watchLabel, &opened)
	if outcome != "ok" || runner != "runner-l1" || watchLabel != "zoo" || opened != 1 {
		t.Fatalf("script record: outcome %q, runner %q, watch %q; threads record: %v opened", outcome, runner, watchLabel, opened)
	}
	var leaked int
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.telemetry where labels::text ~* 'zebra|rescheduled|find why'`).Scan(&leaked)
	if leaked > 0 {
		t.Fatalf("%d records carry words of the finding, the prompt or the answer", leaked)
	}

	// A run recorded before Threads were named so (no patch step; its record step telemetry:cases:1)
	// replays the old path: DBOS matches every recorded step by name, and nothing is written again.
	old := intake + ".old"
	if _, err := l.srv.Pool.Exec(ctx, fmt.Sprintf(`
		create temp table ws as select * from dbos.workflow_status where workflow_uuid = '%[1]s';
		update ws set workflow_uuid = '%[2]s', status = 'MAX_RECOVERY_ATTEMPTS_EXCEEDED';
		insert into dbos.workflow_status select * from ws;
		insert into dbos.workflow_input select '%[2]s', inputs, retention_timestamp from dbos.workflow_input where workflow_uuid = '%[1]s';
		create temp table oo as select * from dbos.operation_outputs where workflow_uuid = '%[1]s' and function_name <> 'DBOS.patch-threads';
		update oo set workflow_uuid = '%[2]s', function_name = replace(function_name, 'telemetry:threads:', 'telemetry:cases:'),
			function_id = function_id - case when function_id > (select function_id from dbos.operation_outputs
				where workflow_uuid = '%[1]s' and function_name = 'DBOS.patch-threads') then 1 else 0 end;
		insert into dbos.operation_outputs select * from oo;`, intake, old)); err != nil {
		t.Fatal(err)
	}
	rh, err := dbos.ResumeWorkflow[flow.ApplyOut](d, old, dbos.WithResumeQueue(flow.QueueCore))
	if err != nil {
		t.Fatal(err)
	}
	var again int
	if _, err := rh.GetResult(dbos.WithHandleTimeout(30 * time.Second)); err != nil {
		t.Fatalf("an old run's replay: %v", err)
	}
	l.srv.Pool.QueryRow(ctx, `select count(*) from town.telemetry where run = $1`, old).Scan(&again)
	if again != 0 {
		t.Fatalf("the replay wrote %d records", again)
	}
}
