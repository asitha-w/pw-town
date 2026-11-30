package know

import (
	"errors"
	"strings"
	"testing"
)

func builtin(t *testing.T, name string) *Type {
	t.Helper()
	b, err := builtins.ReadFile("types/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	ty, err := ParseType(b)
	if err != nil {
		t.Fatal(err)
	}
	return ty
}

func TestProducerSettingStateIsRefused(t *testing.T) {
	err := Check(builtin(t, "work"), "producer:github-sweep", []string{"gh_state", "state"})
	if !errors.Is(err, ErrNotOwner) || !strings.Contains(err.Error(), "state") || !strings.Contains(err.Error(), "owner is human") {
		t.Fatalf("producer writing state: %v; want refused naming the field and its owner", err)
	}
}

func TestHumanSettingGhStateIsRefused(t *testing.T) {
	err := Check(builtin(t, "work"), "human", []string{"gh_state"})
	if !errors.Is(err, ErrNotOwner) || !strings.Contains(err.Error(), "gh_state") || !strings.Contains(err.Error(), "producer:github-sweep") {
		t.Fatalf("human writing gh_state: %v; want refused naming the field and its owner", err)
	}
}

func TestValidWritesPass(t *testing.T) {
	work := builtin(t, "work")
	for writer, fields := range map[string][]string{
		"human":                  {"title", "state", "stage", "priority", "tags", "decision", "context", "log"},
		"producer:github-sweep":  {"gh_state", "gh_updated", "last_actor", "priority", "resource", "log", "title"},
		"producer:trail":         {"log"},
		"producer:investigation": {"log"},
	} {
		if err := Check(work, writer, fields); err != nil {
			t.Errorf("%s writing %v: %v", writer, fields, err)
		}
	}
	for _, sec := range []string{"decision", "context"} {
		if err := Check(work, "producer:trail", []string{sec}); !errors.Is(err, ErrNotOwner) {
			t.Errorf("producer writing a %s entry: %v; want refused", sec, err)
		}
	}
	if err := Check(work, "human", []string{"systems"}); !errors.Is(err, ErrUndeclared) {
		t.Errorf("work.systems (an edge, not a field): %v; want undeclared", err)
	}
}

func TestEdges(t *testing.T) {
	work, system, person := builtin(t, "work"), builtin(t, "system"), builtin(t, "person")
	for _, ok := range []struct {
		src          *Type
		rel, dst, by string
	}{
		{work, "concerns", "system", "producer:github-sweep"},
		{work, "involves", "person", "human"},
		{work, "blocked_by", "work", "human"},
		{system, "part_of", "system", "producer:inventory"},
		{system, "runs_on", "system", "human"},
		{system, "depends_on", "system", "human"},
		{person, "owns", "work", "human"},
		{person, "owns", "system", "human"},
	} {
		if err := CheckEdge(ok.src, ok.rel, ok.dst, ok.by); err != nil {
			t.Errorf("%s %s %s by %s: %v", ok.src.Name, ok.rel, ok.dst, ok.by, err)
		}
	}
	err := CheckEdge(work, "depends_on", "system", "human")
	if !errors.Is(err, ErrUndeclared) || !strings.Contains(err.Error(), "blocked_by, concerns, folds, involves") {
		t.Errorf("undeclared relation: %v; want refused listing work's relations", err)
	}
	if err := CheckEdge(work, "concerns", "person", "human"); !errors.Is(err, ErrUndeclared) || !strings.Contains(err.Error(), "points at system") {
		t.Errorf("wrong target type: %v; want refused", err)
	}
	if err := CheckEdge(system, "depends_on", "system", "producer:inventory"); !errors.Is(err, ErrNotOwner) || !strings.Contains(err.Error(), "owner is human") {
		t.Errorf("wrong writer: %v; want refused", err)
	}
}

func TestParseTypeRefusesBadDocuments(t *testing.T) {
	owners := `"x-owners":{"title":"human","state":"human","decision":"human","context":"human","log":"human|producer:*"}`
	for doc, want := range map[string]string{
		`[]`:                                  "not a JSON object",
		`{"title":"Bad Name",` + owners + `}`: "not a type name",
		`{"title":"t","properties":{"a":{"type":"string"}},` + owners + `}`:                      `property "a" has x-owner ""`,
		`{"title":"t","properties":{"a":{"x-owner":"robot"}},` + owners + `}`:                    `x-owner "robot"`,
		`{"title":"t","properties":{"state":{"x-owner":"human"}},` + owners + `}`:                "column or entry section",
		`{"title":"t","x-owners":{"title":"human"}}`:                                             "x-owners.state",
		`{"title":"t",` + owners + `,"x-relations":{"Depends-On":{"to":["t"],"owner":"human"}}}`: "relation",
		`{"title":"t",` + owners + `,"x-relations":{"uses":{"to":[],"owner":"human"}}}`:          "relation",
	} {
		if _, err := ParseType([]byte(doc)); !errors.Is(err, ErrBadType) || !strings.Contains(err.Error(), want) {
			t.Errorf("ParseType(%s) = %v; want a bad type naming %q", doc, err, want)
		}
	}
}
