package watch

import (
	"strings"
	"testing"
	"time"
)

const script = `#!/usr/bin/env python3
# pw-watch: crashloops
# every: 1m          # guard: minimum 1m
# timeout: 20s
# output: works
# nodes: system/shop, service/web
# max_output: 64kb
# respond: "Find why the pod crash loops; check logs, events, last rollout."
import json
print("hello")
`

func TestParse(t *testing.T) {
	s, err := Parse(script)
	if err != nil {
		t.Fatal(err)
	}
	if s.Name != "crashloops" || s.Lang != "python3" || s.Every != time.Minute || s.Timeout != 20*time.Second ||
		s.Output != "works" || s.MaxOutput != 64<<10 || len(s.Nodes) != 2 || s.Nodes[1] != "service/web" ||
		!strings.HasPrefix(s.Respond, "Find why") || s.CallsPerHour() != 60 {
		t.Fatalf("parsed %+v", s)
	}
	min, _ := Parse("#!/bin/sh\n# pw-watch: disk\n# every: 5m\necho\n")
	if min == nil || min.Timeout != DefaultTimeout || min.Output != "works" || min.Respond != "" {
		t.Fatalf("defaults %+v", min)
	}
	k, err := Parse(strings.Replace(script, "# output: works", "# output: knowledge", 1))
	if err != nil || k.Output != "knowledge" {
		t.Fatalf("knowledge: %v", err)
	}
}

// TestParseGuards holds the cases that must stay refused.
func TestParseGuards(t *testing.T) {
	for name, tc := range map[string]struct{ from, to string }{
		"too often":          {"# every: 1m ", "# every: 10s "},
		"too rare":           {"# every: 1m ", "# every: 25h "},
		"timeout too long":   {"# timeout: 20s", "# timeout: 10m"},
		"timeout >= every":   {"# timeout: 20s", "# timeout: 1m"},
		"no shebang":         {"#!/usr/bin/env python3\n", ""},
		"bash":               {"#!/usr/bin/env python3", "#!/bin/bash"},
		"unknown key":        {"# output: works", "# output: works\n# evry: 2m"},
		"bad output":         {"# output: works", "# output: events"},
		"bad name":           {"# pw-watch: crashloops", "# pw-watch: Crash Loops"},
		"no every":           {"# every: 1m          # guard: minimum 1m\n", ""},
		"bad node":           {"system/shop", "System Shop"},
		"output cap":         {"# max_output: 64kb", "# max_output: 2mb"},
		"twice":              {"# output: works", "# output: works\n# output: works"},
		"long respond":       {"Find why the pod", strings.Repeat("x", 600)},
		"passes, never read": {"# output: works", "# output: works\n# passes: 2"},
	} {
		if _, err := Parse(strings.Replace(script, tc.from, tc.to, 1)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := Parse(strings.Replace(script, "#!/usr/bin/env python3", "#!/bin/sh", 1)); err != nil {
		t.Errorf("sh: %v", err)
	}
	if _, err := Parse("#!/bin/sh\n" + strings.Repeat("x", MaxScriptSize)); err == nil {
		t.Error("oversized script accepted")
	}
}

func TestFindings(t *testing.T) {
	s, _ := Parse(script)
	fs, err := s.Findings([]byte(`{"key": "shop/web-1", "summary": "CrashLoopBackOff", "details": {"ns": "shop"}}
{"key": "shop/web-2", "summary": "x", "nodes": ["service/web2"]}

`), 0)
	if err != nil || len(fs) != 2 || fs[0].Nodes[0] != "system/shop" || fs[1].Nodes[0] != "service/web2" {
		t.Fatalf("findings %+v %v", fs, err)
	}
	if fs, err := s.Findings(nil, 0); err != nil || len(fs) != 0 {
		t.Fatal("no output is nothing wrong")
	}
	for name, out := range map[string]string{
		"not json":       "hello",
		"no key":         `{"summary": "x"}`,
		"no summary":     `{"key": "x"}`,
		"unknown field":  `{"key": "x", "summary": "y", "severity": 1}`,
		"array":          `[1]`,
		"details string": `{"key": "x", "summary": "y", "details": "z"}`,
		"bad node":       `{"key": "x", "summary": "y", "nodes": ["Bad"]}`,
		"over the cap":   `{"key": "x", "summary": "` + strings.Repeat("y", 70<<10) + `"}`,
	} {
		if _, err := s.Findings([]byte(out), 0); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := s.Findings([]byte(`{"key": "x", "summary": "y"}`), 1); err == nil {
		t.Error("non-zero exit accepted")
	}
}
