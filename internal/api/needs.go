package api

// What a Needs-you row asks about, in full: who asked and why, the exact
// command or script or plan, and what acting does. Read from the tables and, for a refused call,
// from its askTool event, as GET /v1/calls/{id} does.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/plan"
	"github.com/asitha-w/pw-town/internal/runes"
)

// what fills a blocked inbox row's investigation, asker, effect and details.
func (s *Server) what(ctx context.Context, a *client.Attention) {
	sk, sid, _ := strings.Cut(a.Subject, ":")
	a.Asker = asker(a.Author)
	if sk == "inv" || sk == "task" {
		a.Investigation, _, _ = strings.Cut(sid, ".")
	}
	w := &client.What{}
	switch a.Key {
	case "inbox:approval:def/watch":
		kind, rest, _ := strings.Cut(sid, "/")
		name, v, _ := strings.Cut(rest, "@")
		fmt.Sscan(v, &w.Version)
		var h struct {
			Every       int64    `json:"every"`
			Output      string   `json:"output"`
			Connections []string `json:"connections"`
		}
		var header, trial json.RawMessage
		var body, by string
		if s.Pool.QueryRow(ctx, `select header, coalesce(trial, '{}'), body, proposed_by from town.defs where kind = $1 and name = $2
			and version = $3`, kind, name, w.Version).Scan(&header, &trial, &body, &by) != nil {
			break
		}
		json.Unmarshal(header, &h)
		w.Name, w.Output, w.Connections, a.Asker = name, h.Output, h.Connections, asker(by)
		w.Every = strings.Replace(strings.Replace(time.Duration(h.Every).String(), "m0s", "m", 1), "h0m", "h", 1) // 1h0m0s → 1h
		for _, l := range strings.Split(body, "\n") {
			if toolLine.MatchString(l) && len(w.Reads) < 8 {
				w.Reads = append(w.Reads, runes.Cut(strings.TrimSpace(l), 160, "…"))
			}
		}
		var t struct {
			OK       bool   `json:"ok"`
			Findings int    `json:"findings"`
			Error    string `json:"error"`
		}
		if json.Unmarshal(trial, &t) == nil && string(trial) != "{}" {
			w.Trial = fmt.Sprintf("ok %v, %d findings %s", t.OK, t.Findings, runes.Cut(t.Error, 300, "…"))
		}
	case "inbox:direction:question":
		if sk == "task" {
			a.Asker += ", through the Mayor"
		}
	case "inbox:direction:plan":
		if strings.HasPrefix(a.Body, planMore) { // the judge's next round; otherwise no plan exists yet
			w.Steps, w.Reason = s.proposed(ctx, a.Investigation)
			a.Asker = "the Mayor"
		}
	}
	if w.Name != "" || len(w.Steps) > 0 {
		a.What = w
	}
}

// toolLine finds the lines of a watch's script that run one of the keys' tools, also as an argv list.
var toolLine = regexp.MustCompile(`(^|[\s"'\[(])(kubectl|az|gh|gcx)\W{1,4}[a-z]+`)

// planMore starts the body of the inbox row of a judge's next round (flow's confirm).
const planMore = "The Mayor wants another round"

// proposed is the round the Mayor's latest turn proposes for inv, and why.
func (s *Server) proposed(ctx context.Context, inv string) ([]client.InvStep, string) {
	var t plan.Turn
	if s.Pool.QueryRow(ctx, `select result from town.tasks where investigation = $1 and step = 'mayor' and result->>'verdict' = 'more'
		order by started_at desc limit 1`, inv).Scan(&t) != nil {
		return nil, ""
	}
	out := []client.InvStep{}
	for _, st := range t.Steps {
		out = append(out, client.InvStep{ID: st.ID, Do: st.Do, State: "proposed", Text: stepText(st)})
	}
	return out, t.Why
}

// stepText is what a plan step does, in its writer's words: the prompt, the command, the question.
func stepText(st plan.Step) string {
	switch st.Do {
	case plan.DoAsk:
		return runes.Cut(st.Question, 300, "…")
	}
	return runes.Cut(st.Prompt, 300, "…")
}

// asker names who wrote a row or proposed a definition, in the code's words.
func asker(by string) string {
	k, v, _ := strings.Cut(by, ":")
	switch {
	case k == "task" && strings.Contains(v, ".mayor."):
		return "the Mayor (" + v + ")"
	case k == "task":
		return "worker step " + v
	case k == "watch":
		return "watch " + v
	case k == "mayor" || k == "judge":
		return "the Mayor"
	case k == "session":
		return "your session"
	case k == "core":
		return "the town's code"
	}
	return by
}
