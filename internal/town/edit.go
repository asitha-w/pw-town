package town

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// tree is the config as plain maps, for dotted-path edits.
func (c *Config) tree() (map[string]any, error) {
	b, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	return m, yaml.Unmarshal(b, &m)
}

// walk finds the parent and key of a dotted path; runners.<name> picks the runner by name.
func walk(m map[string]any, path string, create bool) (map[string]any, string, error) {
	parts := strings.Split(path, ".")
	cur := m
	for i := 0; i < len(parts)-1; i++ {
		p := parts[i]
		next, ok := cur[p]
		if !ok || next == nil {
			if !create {
				return nil, "", fmt.Errorf("%s: no such key", strings.Join(parts[:i+1], "."))
			}
			next = map[string]any{}
			cur[p] = next
		}
		switch n := next.(type) {
		case map[string]any:
			cur = n
		case []any:
			i++
			j := slices.IndexFunc(n, func(x any) bool { r, _ := x.(map[string]any); return r != nil && r["name"] == parts[i] })
			if j < 0 {
				return nil, "", fmt.Errorf("%s: no entry named %q", strings.Join(parts[:i], "."), parts[i])
			}
			cur = n[j].(map[string]any)
		default:
			return nil, "", fmt.Errorf("%s is a value, not a section", strings.Join(parts[:i+1], "."))
		}
	}
	return cur, parts[len(parts)-1], nil
}

// Get returns the value at a dotted path as YAML.
func (c *Config) Get(path string) (string, error) {
	m, err := c.tree()
	if err != nil {
		return "", err
	}
	if path == "" {
		b, _ := yaml.Marshal(m)
		return string(b), nil
	}
	parent, key, err := walk(m, path, false)
	if err != nil {
		return "", err
	}
	v, ok := parent[key]
	if !ok {
		return "", fmt.Errorf("%s: no such key", path)
	}
	b, _ := yaml.Marshal(v)
	return string(b), nil
}

// Set returns a copy of c with the dotted path set to value (YAML: a scalar, [a, b] or {k: v}),
// or "null" to remove a key. The result is parsed and validated; an invalid result is an error
// and c is unchanged.
func (c *Config) Set(path, value string) (*Config, error) {
	m, err := c.tree()
	if err != nil {
		return nil, err
	}
	parent, key, err := walk(m, path, true)
	if err != nil {
		return nil, err
	}
	var v any
	if err := yaml.Unmarshal([]byte(value), &v); err != nil {
		return nil, fmt.Errorf("value %q: %w", value, err)
	}
	if v == nil {
		delete(parent, key)
	} else {
		parent[key] = v
	}
	return c.from(m)
}

func (c *Config) from(m map[string]any) (*Config, error) {
	b, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	n, err := Parse(b)
	if err != nil {
		return nil, err
	}
	n.doc = c.doc
	if ps := n.Errors(); len(ps) > 0 {
		var msgs []string
		for _, p := range ps {
			msgs = append(msgs, p.String())
		}
		return nil, fmt.Errorf("not written: %s", strings.Join(msgs, "; "))
	}
	return n, nil
}

// AddRunner returns a copy of c with a new runner.
func (c *Config) AddRunner(r Runner) (*Config, error) {
	n := *c
	n.Runners = append(slices.Clone(c.Runners), r)
	m, err := n.tree()
	if err != nil {
		return nil, err
	}
	return c.from(m)
}

// Applied is the copy of town.yaml the last pw config apply applied.
const Applied = StateDir + "/applied.yaml"

// Diff is a line diff of a and b: lines only in a start with "- ", only in b with "+ ".
func Diff(a, b string) []string {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	l := make([][]int, len(x)+1)
	for i := range l {
		l[i] = make([]int, len(y)+1)
	}
	for i := len(x) - 1; i >= 0; i-- {
		for j := len(y) - 1; j >= 0; j-- {
			if x[i] == y[j] {
				l[i][j] = l[i+1][j+1] + 1
			} else {
				l[i][j] = max(l[i+1][j], l[i][j+1])
			}
		}
	}
	var out []string
	i, j := 0, 0
	for i < len(x) || j < len(y) {
		switch {
		case i < len(x) && j < len(y) && x[i] == y[j]:
			i, j = i+1, j+1
		case j < len(y) && (i == len(x) || l[i][j+1] >= l[i+1][j]):
			out = append(out, "+ "+y[j])
			j++
		default:
			out = append(out, "- "+x[i])
			i++
		}
	}
	return out
}
