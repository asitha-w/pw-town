package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/inbox"
	"github.com/asitha-w/pw-town/internal/town"
)

// W1: the overseer changes town.yaml while an investigation waits on pw plan ok, and the core
// restarts. The replay takes the path it took (autonomy, max rounds and the question rule as the
// investigation started with them), so it waits on, and runs the round when you say ok.
func TestReplayKeepsStartSettings(t *testing.T) {
	l := startLiveTown(t)
	ctx := context.Background()
	startFakeSteps(t, l, func(in flow.StepIn, n int) flow.StepOut {
		switch {
		case in.Role == "mayor" && promptKind(in.Prompt) == ":plan":
			return flow.StepOut{Outcome: "result", Result: json.RawMessage(`{"plan": {"goal": "g", "steps": [{"id": "A", "do": "agent", "prompt": "look"}]}}`)}
		case in.Role == "mayor" && n == 0:
			return result(map[string]any{"verdict": "more", "why": "w", "steps": []map[string]any{{"id": "D", "do": "agent", "prompt": "events"}}})
		case in.Role == "mayor":
			return result(map[string]any{"verdict": "answer", "answer": "it was D", "evidence": []map[string]string{{"node": "system/shop", "note": "n"}}})
		}
		return finding("pods are fine", 0.9)
	})
	threadID, id := openThread(t, l, "shop/replay")
	waitRow(t, l, threadID, "plan")
	l.stop()

	c, err := town.Load(l.dir)
	if err != nil {
		t.Fatal(err)
	}
	c.Autonomy, c.Limits.MaxRounds, c.HITL.OnQuestionTimeout = "autonomous", 1, "fail"
	if err := c.Save(l.dir); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s2, stop2, err := StartCore(cctx, CoreConfig{Dir: l.dir, DatabaseURL: l.dbURL, Version: "test", Log: slog.New(slog.DiscardHandler), Register: registerTest})
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	l.srv = s2
	row := waitRow(t, l, threadID, "plan")
	if _, _, err := s2.closeRow(ctx, row.ID, "ok", "session", func(inbox.Row) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if out := awaitInvestigation(t, s2.Core.F.Ctx, id); out.Outcome != "answered" {
		t.Fatalf("outcome %+v", out)
	}
}
