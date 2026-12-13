package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/asitha-w/pw-town/internal/api/client"
)

func newResult() *cobra.Command {
	var finding, raw, planArg, verdict, answer, action, steps, question, why, forStep, playbook, after, pr, afterMerge, verify string
	var evidence, replies []string
	var confidence float64
	cmd := &cobra.Command{
		Use:   "result",
		Short: "End your step with its result (workers and Mayor turns)",
		Long: `A worker ends its step with one finding, the evidence it rests on, and a confidence:

  pw result --finding "revision 14 changed the config map" \
    --evidence call-01JD...="rollout history shows revision 14 at 10:02" \
    --evidence system/shop="the owner node" --confidence 0.8

Each --evidence is <id>=<note>: a call id (call-...) of this step, printed by pw x after the
command's output, or a knowledge node id. At least one is needed. --json '<object>' gives the
whole result instead.

A step that changed something says how the town follows it, with reads only:

  --pull-request o/shop#12 [--after-merge "<what to do once it merged>"]
      the pull request it opened (pw x printed its URL); the Work waits for it to merge
  --verify '{connection: kube, command: [kubectl, get, deploy/web], shows: "1/1"}'
      a read that shows the change worked; a watch's Work needs none: its finding going is the proof

A Mayor turn submits a plan or a verdict:

  pw result --plan '<the plan as YAML or JSON>'      (or a file name)
  pw result --verdict answer --action none --answer "<text>" --evidence call-...="<note>"
      --playbook '<YAML: the playbook used and whether it held, or one to write or change; or none: <why>>'
  pw result --verdict more --steps '<steps as YAML or JSON>' --why "<text>"
  pw result --verdict ask --question "<text>" --why "<text>"
  pw result --verdict later --after 6h --why "<what may have changed by then>"

A parked worker's question (shown in the judge prompt) is answered with --reply <step>="<text>"
on a more verdict (with or without --steps), or sent to the overseer with --verdict ask
--for <step> --why "<text>".

--action says what the answer asks of the overseer: none, or approval, merge or direction, which
puts it in their inbox; the answer's first line then opens with Approve, Merge or Decide.

--verdict also takes the whole verdict as JSON. If the result is refused, the message says why:
fix it and run pw result again. After it is accepted, stop: the step is over and its token no
longer works.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var body json.RawMessage
			var err error
			switch verdict {
			case "answer", "more", "ask":
				body, err = verdictBody(verdict, answer, action, steps, question, why, forStep, playbook, evidence, replies)
			case "later":
				body, err = json.Marshal(map[string]string{"verdict": verdict, "after": after, "why": why})
			default:
				body, err = resultBody(finding, evidence, confidence, raw, planArg, verdict, cmd.Flags().Changed("confidence"))
				if err == nil && (pr != "" || verify != "") {
					body, err = following(body, pr, afterMerge, verify)
				}
			}
			if err != nil {
				return err
			}
			if err := do(cmd, http.MethodPost, "/v1/runs/self/result", body, nil); err != nil {
				if e, ok := err.(*client.Error); ok && e.Status == http.StatusConflict {
					return exitErr(ExitStopped, "%s", e.Msg)
				}
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "result accepted; your step is done")
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&finding, "finding", "", "what you found, 1 to 2000 characters")
	f.StringArrayVar(&evidence, "evidence", nil, "<call id or node id>=<note>; repeat for each")
	f.Float64Var(&confidence, "confidence", 0, "0 to 1")
	f.StringVar(&raw, "json", "", "the whole result as a JSON object")
	f.StringVar(&pr, "pull-request", "", "the pull request this step opened, <owner>/<repo>#<number>")
	f.StringVar(&afterMerge, "after-merge", "", "with --pull-request: what to do once it merged")
	f.StringVar(&verify, "verify", "", "a read that shows the change worked, as YAML: connection, command, shows")
	f.StringVar(&planArg, "plan", "", "a Mayor turn: the plan (YAML or JSON), or a file holding it")
	f.StringVar(&verdict, "verdict", "", "a Mayor turn: answer, more, ask or later (or the whole verdict as JSON, or a file)")
	f.StringVar(&answer, "answer", "", "with --verdict answer: the answer")
	f.StringVar(&action, "action", "", "with --verdict answer: what it asks of the overseer: none, approval, merge or direction")
	f.StringVar(&steps, "steps", "", "with --verdict more: the new steps (YAML or JSON list, or {steps: [...]})")
	f.StringVar(&question, "question", "", "with --verdict ask: your question to the overseer")
	f.StringVar(&why, "why", "", "with --verdict more, ask or later: why")
	f.StringVar(&after, "after", "", "with --verdict later: how long the Work sleeps before you judge it again (30m, 6h, 2d)")
	f.StringArrayVar(&replies, "reply", nil, "with --verdict more: <parked step>=<reply to its worker>; repeat for each")
	f.StringVar(&forStep, "for", "", "with --verdict ask: the parked step whose question goes to the overseer")
	f.StringVar(&playbook, "playbook", "", "with --verdict answer: what you learned about a playbook, as YAML (id, worked or fit: false, note; title, summary, when, goal, steps, limits to write or change one)")
	return cmd
}

// verdictBody builds a Mayor's verdict from flags.
func verdictBody(verdict, answer, action, steps, question, why, forStep, playbook string, evidence, replies []string) (json.RawMessage, error) {
	v := map[string]any{"verdict": verdict}
	switch verdict {
	case "answer":
		ev, err := evidenceList(evidence)
		if err != nil {
			return nil, err
		}
		v["answer"], v["action"], v["evidence"] = answer, action, ev
		if playbook != "" {
			// id, worked, fit, note, title and summary are the report's own; every other key is a
			// field of the playbook (when, goal, steps, limits, cause, aliases)
			var doc map[string]any
			if err := yaml.Unmarshal([]byte(playbook), &doc); err != nil || doc == nil {
				return nil, fmt.Errorf("--playbook: YAML with id and what you learned (%v)", err)
			}
			rb, fields := map[string]any{}, map[string]any{}
			for k, val := range doc {
				switch k {
				case "id", "worked", "fit", "note", "title", "summary", "none":
					rb[k] = val
				default:
					fields[k] = val
				}
			}
			if len(fields) > 0 {
				rb["fields"] = fields
			}
			v["playbook"] = rb
		}
	case "more":
		if steps != "" {
			var list any
			if err := yaml.Unmarshal([]byte(steps), &list); err != nil {
				return nil, fmt.Errorf("--steps: %w", err)
			}
			if m, ok := list.(map[string]any); ok {
				list = m["steps"]
			}
			v["steps"] = list
		}
		v["why"] = why
		if len(replies) > 0 {
			rs := map[string]string{}
			for _, x := range replies {
				id, text, ok := strings.Cut(x, "=")
				if !ok {
					return nil, fmt.Errorf("--reply %q: use <step>=<reply>", x)
				}
				rs[id] = text
			}
			v["replies"] = rs
		}
	case "ask":
		v["question"], v["why"] = question, why
		if forStep != "" {
			v["for"] = forStep
		}
	}
	return json.Marshal(v)
}

// following adds the pull request and the verify read to a worker's result.
func following(body json.RawMessage, pr, afterMerge, verify string) (json.RawMessage, error) {
	var r map[string]any
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	if pr != "" {
		repo, num, ok := strings.Cut(pr, "#")
		n, err := strconv.Atoi(num)
		if !ok || err != nil {
			return nil, fmt.Errorf("--pull-request %q: use <owner>/<repo>#<number>", pr)
		}
		r["pull_request"] = map[string]any{"repo": repo, "number": n, "after_merge": afterMerge}
	}
	if verify != "" {
		var v any
		if err := yaml.Unmarshal([]byte(verify), &v); err != nil {
			return nil, fmt.Errorf("--verify: %w", err)
		}
		r["verify"] = v
	}
	return json.Marshal(r)
}

// resultBody builds the JSON body of POST /v1/runs/self/result from the flags.
func resultBody(finding string, evidence []string, confidence float64, raw, planArg, verdict string, hasConf bool) (json.RawMessage, error) {
	switch {
	case planArg != "":
		b, err := inlineOrFile(planArg)
		if err != nil {
			return nil, err
		}
		var p any
		if err := yaml.Unmarshal(b, &p); err != nil {
			return nil, fmt.Errorf("plan: %w", err)
		}
		if m, ok := p.(map[string]any); ok && len(m) == 1 && m["plan"] != nil {
			p = m["plan"] // {"plan": {...}} as well as the plan itself
		}
		return json.Marshal(map[string]any{"plan": p})
	case verdict != "":
		b, err := inlineOrFile(verdict)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(b), nil
	case raw != "":
		return json.RawMessage(raw), nil
	}
	if finding == "" || !hasConf {
		return nil, fmt.Errorf("give --finding, --evidence and --confidence (or --json, --plan, --verdict)")
	}
	ev, err := evidenceList(evidence)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"finding": finding, "evidence": ev, "confidence": confidence})
}

func evidenceList(evidence []string) ([]map[string]string, error) {
	ev := []map[string]string{}
	for _, e := range evidence {
		id, note, ok := strings.Cut(e, "=")
		if !ok {
			return nil, fmt.Errorf("--evidence %q: use <call id or node id>=<note>", e)
		}
		kind := "node"
		if strings.HasPrefix(id, "call-") {
			kind = "call"
		}
		ev = append(ev, map[string]string{kind: id, "note": note})
	}
	return ev, nil
}

// inlineOrFile is the value itself when it reads as YAML or JSON text (an agent has no tool to
// write a file), else the file it names, or stdin for -.
func inlineOrFile(v string) ([]byte, error) {
	t := strings.TrimSpace(v)
	if strings.ContainsAny(t, "\n{:") {
		return []byte(v), nil
	}
	if t == "-" {
		return io.ReadAll(os.Stdin)
	}
	return os.ReadFile(t)
}
