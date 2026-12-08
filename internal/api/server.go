package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/view"
)

// Server is the core's HTTP API: the one door (P7).
type Server struct {
	Pool    *pgxpool.Pool
	Tokens  Tokens
	Log     *slog.Logger
	Version string
	// DBOS reports whether DBOS has launched; nil means "not launched".
	DBOS func() string
	// Messages returns the open messages for a task token and marks them delivered;
	// nil when the server delivers none.
	Messages func(context.Context, client.Principal) []client.Message
	Core     *flow.Core   // the core's workflows
	Town     *town.Config // town.yaml as the core loaded it
	Dir      string       // the town folder
	// OnHeartbeat runs after a runner's heartbeat is stored (M3: wake Threads waiting for it).
	OnHeartbeat func(context.Context, client.Heartbeat)
	Started     time.Time  // when the core started serving
	hall        hall       // the Town Hall's cache and stream (townhall.go)
	View        *view.View // the read-only pages; nil serves the API only
}

// route is one row of the route table: the roles that may call it and its handler.
type route struct {
	pattern string // "METHOD /path"
	roles   []string
	handle  func(*Server, http.ResponseWriter, *http.Request)
}

// knowReaders are the roles that read knowledge.
var knowReaders = []string{Session, Task, View}

var routes = []route{
	{"GET /health", []string{Anyone}, (*Server).health},
	{"GET /v1/whoami", all, (*Server).whoami},
	{"POST /v1/runners/heartbeat", []string{Runner}, (*Server).heartbeat},
	{"GET /v1/connections", []string{Session, View}, (*Server).connections},
	{"GET /v1/health", []string{Session, View}, (*Server).healthPage},
	{"POST /v1/health", []string{Session, Runner}, (*Server).healthReport},
	{"GET /v1/debug", []string{Session, View, Runner}, (*Server).debug},
	{"GET /v1/inbox", []string{Session, View}, (*Server).inboxList},
	{"GET /v1/inbox/{id}", []string{Session, View}, (*Server).inboxGet},
	{"POST /v1/inbox/{id}/reply", []string{Session}, (*Server).inboxReply},
	{"POST /v1/inbox/{id}/done", []string{Session}, (*Server).inboxDone},
	{"GET /v1/threads", []string{Session, View, Task}, (*Server).threadList},
	{"GET /v1/threads/{id}", []string{Session, View, Task}, (*Server).threadGet},
	{"GET /v1/threads/{id}/log", []string{Session, View}, (*Server).threadLog},
	{"POST /v1/threads", []string{Session}, (*Server).threadOpen},
	{"POST /v1/threads/{id}/say", []string{Session}, (*Server).threadSay},
	{"POST /v1/threads/{id}/reinvestigate", []string{Session}, (*Server).threadReinvestigate},
	{"POST /v1/threads/{id}/seen", []string{Session}, (*Server).threadSeen},
	{"POST /v1/threads/{id}/theme", []string{Session}, (*Server).threadTheme},
	{"POST /v1/themes/rename", []string{Session}, (*Server).themesRename},
	{"POST /v1/themes/sort", []string{Session}, (*Server).themesSort},
	{"POST /v1/defs", []string{Session}, (*Server).defPropose},
	{"GET /v1/defs", []string{Session, View}, (*Server).defList},
	{"GET /v1/defs/{kind}/{name}", []string{Session, View}, (*Server).defGet},
	{"POST /v1/defs/{kind}/{name}/activate", []string{Session}, (*Server).defActivate},
	{"POST /v1/defs/{kind}/{name}/pause", []string{Session}, (*Server).defPause},
	{"POST /v1/defs/{kind}/{name}/resume", []string{Session}, (*Server).defResume},
	{"POST /v1/defs/{kind}/{name}/reject", []string{Session}, (*Server).defReject},
	{"POST /v1/defs/{kind}/{name}/trial", []string{Session}, (*Server).defTrial},
	{"POST /v1/defs/{kind}/{name}/fire", []string{Session}, (*Server).defFire},
	{"POST /v1/tasks/{id}/claim", []string{Runner}, (*Server).taskClaim},
	{"POST /v1/tasks/{id}/progress", []string{Runner}, (*Server).taskProgress},
	{"POST /v1/tasks/{id}/usage", []string{Runner}, (*Server).taskUsage},
	{"PUT /v1/tasks/{id}/transcript", []string{Runner}, (*Server).taskTranscript},
	{"GET /v1/tasks/{id}/transcript", []string{Session, View}, (*Server).taskTranscriptGet},
	{"POST /v1/tasks/self/result", []string{Task}, (*Server).result},
	{"POST /v1/calls/record", []string{Session, Task}, (*Server).callRecord},
	{"GET /v1/roles", []string{Session, View, Task}, (*Server).roleList},
	{"PUT /v1/roles", []string{Session}, (*Server).roleSet},
	{"DELETE /v1/roles/{name}", []string{Session}, (*Server).roleSet},
	{"GET /v1/know/nodes/{id}", knowReaders, (*Server).knowGet},
	{"GET /v1/know/nodes/{id}/describe", knowReaders, (*Server).knowDescribe},
	{"GET /v1/know/nodes/{id}/entries", knowReaders, (*Server).knowEntries},
	{"GET /v1/know/find", knowReaders, (*Server).knowFind},
	{"GET /v1/know/nodes", knowReaders, (*Server).knowList},
	{"GET /v1/know/graph", knowReaders, (*Server).knowGraph},
	{"POST /v1/know/nodes", []string{Session}, (*Server).knowNew},
	{"PATCH /v1/know/nodes/{id}", []string{Session}, (*Server).knowPatch},
	{"POST /v1/know/nodes/{id}/entries", []string{Session}, (*Server).knowEntry},
	{"PUT /v1/know/edges", []string{Session}, (*Server).knowEdge},
	{"DELETE /v1/know/edges", []string{Session}, (*Server).knowEdge},
	{"POST /v1/tasks/self/question", []string{Task}, (*Server).question},
	{"GET /v1/investigations/{id}", []string{Session, View}, (*Server).investigationGet},
	{"POST /v1/stop", []string{Session}, (*Server).stop},
	{"POST /v1/start", []string{Session}, (*Server).start},
	{"POST /v1/clear", []string{Session}, (*Server).clear},
	{"POST /v1/investigations/{id}/plan", []string{Session}, (*Server).investigationPlan},
	{"POST /v1/investigations/{id}/answer", []string{Session}, (*Server).investigationAnswer},
	{"POST /v1/investigations/{id}/stop", []string{Session}, (*Server).investigationStop},
	{"GET /v1/townhall", []string{Session, View}, (*Server).townhall},
	{"GET /v1/short/{id}", []string{Session, View}, (*Server).shortID},
	{"GET /v1/townhall/stream", []string{Session, View}, (*Server).townhallStream},
}

// checkRoutes holds the route table to its rule: every route names its roles, all known ones.
func checkRoutes(rs []route) error {
	known := append([]string{Anyone}, all...)
	for _, r := range rs {
		if len(r.roles) == 0 {
			return fmt.Errorf("route %s names no roles", r.pattern)
		}
		for _, role := range r.roles {
			if !slices.Contains(known, role) {
				return fmt.Errorf("route %s: unknown role %q", r.pattern, role)
			}
		}
	}
	return nil
}

// Handler is the API under /v1 and /health, and the View's pages everywhere else.
func (s *Server) Handler() http.Handler {
	api := s.mux(routes)
	if s.View == nil {
		return api
	}
	pages := s.View.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" || strings.HasPrefix(r.URL.Path, "/v1/") {
			api.ServeHTTP(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
}

func (s *Server) mux(rs []route) http.Handler {
	if err := checkRoutes(rs); err != nil {
		panic(err) // a programming error, caught by TestRouteTable
	}
	m := http.NewServeMux()
	for _, rt := range rs {
		m.HandleFunc(rt.pattern, s.guard(rt.roles, func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(rt.pattern[strings.IndexByte(rt.pattern, ' ')+1:], "/v1/threads/{id}") {
				r.SetPathValue("id", s.threadByName(r.Context(), r.PathValue("id")))
			}
			rt.handle(s, w, r)
		}))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		start := time.Now()
		m.ServeHTTP(sw, r)
		if s.Log != nil && r.URL.Path != "/health" {
			s.Log.Debug("http", "method", r.Method, "path", r.URL.Path, "status", sw.code, "ms", time.Since(start).Milliseconds())
		}
	})
}

// health needs no token: is the core up, is the database reachable, has DBOS launched.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{"core": "up", "version": s.Version, "db": "ok", "dbos": "not launched"}
	code := http.StatusOK
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if s.Pool == nil {
		out["db"], code = "not connected", http.StatusServiceUnavailable
	} else if err := s.Pool.Ping(ctx); err != nil {
		out["db"], code = "unreachable: "+err.Error(), http.StatusServiceUnavailable
	}
	if s.DBOS != nil {
		out["dbos"] = s.DBOS()
	}
	writeJSON(w, code, out)
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) { s.reply(w, r, http.StatusOK, Who(r)) }

// reply writes v as JSON; a response to a task token also carries its open messages.
func (s *Server) reply(w http.ResponseWriter, r *http.Request, code int, v any) {
	p := Who(r)
	if p.Role != Task || s.Messages == nil {
		writeJSON(w, code, v)
		return
	}
	msgs := s.Messages(r.Context(), p)
	var obj map[string]any
	if b, err := json.Marshal(v); len(msgs) == 0 || err != nil || json.Unmarshal(b, &obj) != nil || obj == nil {
		writeJSON(w, code, v)
		return
	}
	obj["messages"] = msgs
	writeJSON(w, code, obj)
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) { w.code = c; w.ResponseWriter.WriteHeader(c) }

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter } // Flush for the stream

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// CoreConfig is what `pw core` needs.
type CoreConfig struct {
	Dir         string // the town folder
	DatabaseURL string // as the pw_core role
	AdminURL    string // a role that may create roles, to ensure pw_core and pw_dbos; optional
	Listen      string // ":8080" in the container, published to 127.0.0.1 only
	Version     string
	Log         *slog.Logger
	Register    func(dbos.Context, *flow.Core) // more workflows (tests)
}

// RunCore ensures the roles, connects as pw_core, migrates, launches DBOS, and serves the API
// until ctx ends.
func RunCore(ctx context.Context, c CoreConfig) error {
	s, stop, err := StartCore(ctx, c)
	if err != nil {
		return err
	}
	defer stop()
	ln, err := net.Listen("tcp", c.Listen)
	if err != nil {
		return fmt.Errorf("core: %w", err)
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		srv.Shutdown(sctx)
	}()
	c.Log.Info("core listening", "addr", ln.Addr().String(), "version", c.Version)
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("core: %w", err)
	}
	return nil
}

// StartCore does everything RunCore does but serve: the Server and a stop function.
func StartCore(ctx context.Context, c CoreConfig) (*Server, func(), error) {
	cfg, err := town.Load(c.Dir)
	if err != nil {
		return nil, nil, err
	}
	tokens, err := LoadTokens(filepath.Join(c.Dir, town.SecretsDir, town.SecretTokensJSON))
	if err != nil {
		return nil, nil, err
	}
	if c.AdminURL != "" {
		if err := ensureRoles(ctx, c); err != nil {
			return nil, nil, err
		}
	}
	pool, err := store.Open(ctx, c.DatabaseURL)
	if err != nil {
		return nil, nil, err
	}
	if err := store.Migrate(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, err
	}
	if old, err := store.OldThreadShape(ctx, pool); err != nil || old {
		if err == nil {
			if c.Log != nil {
				c.Log.Info("the town keeps its threads under their old name (town.cases): moving them to town.threads, once")
			}
			err = store.MoveThreads(ctx, pool)
		}
		if err != nil {
			pool.Close()
			return nil, nil, err
		}
	}
	if err := know.LoadBuiltins(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, err
	}
	if err := LoadRoles(ctx, pool, cfg); err != nil {
		pool.Close()
		return nil, nil, err
	}
	if err := SyncConnections(ctx, pool, cfg); err != nil {
		pool.Close()
		return nil, nil, err
	}
	core := &flow.Core{Pool: pool, Town: cfg}
	f, err := flow.Launch(ctx, flow.Options{ExecutorID: "core", Pool: pool, Listen: []string{flow.QueueCore},
		Town: cfg, Logger: c.Log, Register: func(d dbos.Context) {
			core.RegisterCore(d)
			if c.Register != nil {
				c.Register(d, core)
			}
		}})
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	core.F = f
	if err := store.GrantDBOS(ctx, pool, "pw_dbos"); err != nil {
		c.Log.Warn("grant dbos", "err", err)
	}
	if n, err := sweepStale(ctx, pool, f.Ctx); err != nil {
		c.Log.Warn("stale workflows", "err", err)
	} else if n > 0 {
		c.Log.Info("stale workflows cancelled", "count", n, "version", flow.VersionTown)
	}
	if err := core.SyncSchedules(ctx); err != nil { // the watches' schedules follow defs, also after a restore
		c.Log.Warn("watch schedules", "err", err)
	}
	s := &Server{Pool: pool, Tokens: tokens, Log: c.Log, Version: c.Version, Core: core, Town: cfg, Dir: c.Dir, Started: time.Now(),
		DBOS: func() string { return "launched" }}
	s.View = view.New(s, cfg.Name)
	s.OnHeartbeat = s.wakeRunnerWaits
	s.Messages = s.messages
	return s, func() { f.Shutdown(); pool.Close() }, nil
}

// ensureRoles creates the town's database if needed and the pw_core and pw_dbos roles.
func ensureRoles(ctx context.Context, c CoreConfig) error {
	admin, err := pgxpool.New(ctx, c.AdminURL)
	if err != nil {
		return err
	}
	var n int
	admin.QueryRow(ctx, `SELECT count(*) FROM pg_database WHERE datname = $1`, town.DBName).Scan(&n)
	if n == 0 {
		if _, err := admin.Exec(ctx, "CREATE DATABASE "+town.DBName); err != nil {
			admin.Close()
			return err
		}
	}
	admin.Close()
	u, err := url.Parse(c.AdminURL)
	if err != nil {
		return err
	}
	u.Path = "/" + town.DBName
	db, err := pgxpool.New(ctx, u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector; CREATE EXTENSION IF NOT EXISTS pg_trgm"); err != nil {
		return err
	}
	core, err1 := town.ReadSecret(c.Dir, town.DBPasswordFile("pw_core"))
	dbosPW, err2 := town.ReadSecret(c.Dir, town.DBPasswordFile("pw_dbos"))
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	return store.EnsureRoles(ctx, db, store.Role{Name: "pw_core", Password: core}, store.Role{Name: "pw_dbos", Password: dbosPW})
}
