package town

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Problem is one entry of the problem catalogue seen now, as pw doctor and the page show it.
type Problem struct {
	ID       string `json:"id"`
	Subject  string `json:"subject"`
	Severity string `json:"severity"` // broken | degraded | note
	Title    string `json:"title"`
	Evidence string `json:"evidence"`
	Fix      string `json:"fix"`
	Class    string `json:"class"` // safe | proposal | overseer
	Since    string `json:"since,omitempty"`
}

// Kind is a row of the catalogue: who finds it, how bad it is, who may fix it.
type Kind struct{ FoundBy, Severity, Class, Fix string }

// Catalogue is every problem the town can report; TestCatalogue holds it to its checks.
var Catalogue = map[string]Kind{
	"core-down":          {"CLI", "broken", "safe", "pw up"},
	"postgres-down":      {"CLI, core", "broken", "safe", "pw up"},
	"config-invalid":     {"CLI", "broken", "safe", "pw config validate"},
	"config-drift":       {"CLI", "degraded", "safe", "pw config apply"},
	"runner-missing":     {"core", "broken", "safe", "pw config apply"},
	"local-runner-dead":  {"CLI", "broken", "safe", "pw config apply"},
	"queue-unserved":     {"core", "broken", "safe", "pw config apply"},
	"queue-backed-up":    {"core", "degraded", "safe", "pw config set runners.<n>.count <k>"},
	"workflow-stuck":     {"core", "degraded", "safe", "pw down, then pw up"},
	"work-dead":          {"core", "degraded", "safe", "pw end <work>"},
	"waits-differ":       {"core", "degraded", "safe", "none: the cache now holds what DBOS holds"},
	"connection-failing": {"core", "broken", "overseer", "pw connection login <name>"},
	"claude-auth":        {"core", "broken", "overseer", "pw secret claude"},
	"claude-limited":     {"core", "degraded", "note", "wait"},
	"spend-near":         {"core", "note", "safe", "none"},
	"spend-over":         {"core", "degraded", "safe", "pw config set limits..."},
	"town-stopped":       {"core", "degraded", "safe", "pw start"},
	"watch-failing":      {"core", "degraded", "safe", "pw show <watch>"},
	"knowledge-invalid":  {"core", "degraded", "overseer", "fix the file, then pw know check"},
	"disk-low":           {"CLI", "degraded", "safe", "free disk space"},
}

// NewProblem fills severity and class from the catalogue; fix defaults to its fix.
func NewProblem(id, subject, title, evidence, fix string) Problem {
	k, ok := Catalogue[id]
	if !ok {
		panic("problem not in the catalogue: " + id)
	}
	if fix == "" {
		fix = k.Fix
	}
	return Problem{ID: id, Subject: subject, Severity: k.Severity, Title: title, Evidence: evidence, Fix: fix, Class: k.Class}
}

// Health is what the core's /health answered, or why it did not.
type Health struct {
	Up    bool
	DB    string
	Error string
}

// CoreHealth asks the core's /health within the timeout.
func CoreHealth(port int, timeout time.Duration) Health {
	return HealthAt(fmt.Sprintf("127.0.0.1:%d", port), timeout)
}

// HealthAt asks /health at host:port.
func HealthAt(hostport string, timeout time.Duration) Health {
	hc := http.Client{Timeout: timeout}
	r, err := hc.Get("http://" + hostport + "/health")
	if err != nil {
		return Health{Error: err.Error()}
	}
	defer r.Body.Close()
	var b map[string]string
	json.NewDecoder(r.Body).Decode(&b)
	return Health{Up: true, DB: b["db"]}
}

// FreeDisk is the free bytes on the file system holding dir.
func FreeDisk(dir string) uint64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return uint64(st.Bavail) * uint64(st.Bsize)
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

const gb = 1 << 30

// DiskProblem is disk-low for the town folder, or nil.
func DiskProblem(dir string) *Problem {
	free, state := FreeDisk(dir), dirSize(filepath.Join(dir, StateDir))
	if (free > 0 && free < 2*gb) || state > 5*gb {
		i := NewProblem("disk-low", "town", "Disk is low", fmt.Sprintf("free %.1f GB; .pw/state %.1f GB", float64(free)/gb, float64(state)/gb), "")
		return &i
	}
	return nil
}

// LocalIDs are the catalogue rows CheckLocal finds.
var LocalIDs = []string{"core-down", "postgres-down", "config-invalid", "config-drift", "local-runner-dead", "disk-low"}

// CheckLocal is the CLI's side of the catalogue: what can be seen from the town folder without
// the core. h is the core's health.
func CheckLocal(dir string, c *Config, h Health) []Problem {
	var out []Problem
	if !h.Up {
		out = append(out, NewProblem("core-down", "core", "The core does not answer", h.Error, ""))
	} else if h.DB != "ok" {
		out = append(out, NewProblem("postgres-down", "postgres", "The core cannot reach Postgres", h.DB, ""))
	}
	if ps := c.Errors(); len(ps) > 0 {
		out = append(out, NewProblem("config-invalid", "town.yaml", "town.yaml is not valid", ps[0].String(), "pw config validate"))
		return out // the rest compares against a config that cannot run
	}
	cur, _ := c.Marshal()
	if old, err := os.ReadFile(filepath.Join(dir, Applied)); err != nil || !bytes.Equal(old, cur) {
		out = append(out, NewProblem("config-drift", "town.yaml", "town.yaml changed since the last apply", "differs from .pw/state/applied.yaml (pw config diff)", ""))
	}
	for _, r := range c.Runners {
		if r.Where == "local" && !c.LocalAlive(dir, r) {
			out = append(out, NewProblem("local-runner-dead", "runner:"+r.Name, "Local runner "+r.Name+" is not running",
				"no live process or service", "pw config restart-runner "+r.Name))
		}
	}
	if i := DiskProblem(dir); i != nil {
		out = append(out, *i)
	}
	return out
}
