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

	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
	"github.com/asitha-w/pw-town/internal/store"
	"github.com/asitha-w/pw-town/internal/town"
	"github.com/asitha-w/pw-town/internal/view"
)

// Server is the core's HTTP API: the one door to the town's state.
type Server struct {
	Pool    *pgxpool.Pool
	Tokens  Tokens
	Log     *slog.Logger
	Version string
	// DBOS reports whether DBOS has launched; nil means "not launched".
	DBOS    func() string
	Core    *flow.Core   // the core's workflows
	Town    *town.Config // town.yaml as the core loaded it
	Dir     string       // the town folder
	Started time.Time    // when the core started serving
	hall    hall         // the change stream (stream.go)
	snap    snap         // the Town Hall's cache (hall.go)
	View    *view.View   // the read-only page; nil serves the API only
	claims  claims       // the attempt of each run whose token was claimed (runs.go)
}

// route is one row of the route table: the callers that may call it and its handler.
type route struct {
	pattern string // "METHOD /path"
	callers []string
	handle  func(*Server, http.ResponseWriter, *http.Request)
}

// knowReaders are the callers that read knowledge.
var knowReaders = []string{Session, Run, Page}

var routes = []route{
	{"GET /health", []string{Anyone}, (*Server).health},
	{"GET /v1/whoami", all, (*Server).whoami},
	{"POST /v1/runners/heartbeat", []string{Runner}, (*Server).heartbeat},
	{"POST /v1/runners/join", []string{Anyone}, (*Server).runnerJoin},
	{"GET /v1/runners", []string{Session, Page}, (*Server).runnerList},
	{"POST /v1/runners/{name}/invite", []string{Session}, (*Server).runnerInvite},
	{"POST /v1/runners/{name}/revoke", []string{Session}, (*Server).runnerRevoke},
	{"GET /v1/runners/self", []string{Runner}, (*Server).runnerSelf},
	{"POST /v1/runners/self/claim", []string{Runner}, (*Server).runnerClaim},
	{"POST /v1/runners/self/handoffs/{id}", []string{Runner}, (*Server).runnerOutcome},
	{"GET /v1/connections", []string{Session, Page}, (*Server).connections},
	{"GET /v1/health", []string{Session, Page}, (*Server).healthPage},
	{"POST /v1/health", []string{Session, Runner}, (*Server).healthReport},
	{"GET /v1/problems", []string{Session, Page, Runner}, (*Server).problems},
	{"POST /v1/work", []string{Session}, (*Server).workStart},
	{"GET /v1/work", []string{Session, Page}, (*Server).workList},
	{"GET /v1/work/{id}", []string{Session, Page}, (*Server).workGet},
	{"GET /v1/townhall", []string{Session, Page}, (*Server).townhall},
	{"POST /v1/work/{id}/stop", []string{Session}, (*Server).workStop},
	{"POST /v1/work/{id}/say", []string{Session}, (*Server).workSay},
	{"POST /v1/work/{id}/again", []string{Session}, (*Server).workAgain},
	{"GET /v1/inbox", []string{Session, Page}, (*Server).inboxList},
	{"POST /v1/inbox/{id}/reply", []string{Session}, (*Server).inboxReply},
	{"POST /v1/defs", []string{Session}, (*Server).defPropose},
	{"GET /v1/defs", []string{Session, Page}, (*Server).defList},
	{"GET /v1/defs/{kind}/{name}", []string{Session, Page}, (*Server).defGet},
	{"GET /v1/defs/watch/{name}/runs", []string{Session, Page}, (*Server).watchRuns},
	{"POST /v1/defs/{kind}/{name}/activate", []string{Session}, (*Server).defActivate},
	{"POST /v1/defs/{kind}/{name}/pause", []string{Session}, (*Server).defPause},
	{"POST /v1/defs/{kind}/{name}/resume", []string{Session}, (*Server).defResume},
	{"POST /v1/defs/{kind}/{name}/reject", []string{Session}, (*Server).defReject},
	{"POST /v1/defs/{kind}/{name}/trial", []string{Session}, (*Server).defTrial},
	{"POST /v1/defs/{kind}/{name}/fire", []string{Session}, (*Server).defFire},
	{"POST /v1/runs/{id}/claim", []string{Runner}, (*Server).runClaim},
	{"POST /v1/runs/{id}/progress", []string{Runner}, (*Server).runProgress},
	{"POST /v1/runs/{id}/usage", []string{Runner}, (*Server).runUsage},
	{"PUT /v1/runs/{id}/transcript", []string{Runner}, (*Server).runTranscript},
	{"GET /v1/runs/{id}/transcript", []string{Session, Page}, (*Server).runTranscriptGet},
	{"GET /v1/runs/{id}", []string{Session, Page}, (*Server).runGet},
	{"GET /v1/records/{id}", []string{Session, Page}, (*Server).recordGet},
	{"POST /v1/runs/self/result", []string{Run}, (*Server).result},
	{"POST /v1/runs/self/question", []string{Run}, (*Server).question},
	{"POST /v1/runs/self/wait", []string{Run}, (*Server).wait},
	{"POST /v1/calls", []string{Session, Run}, (*Server).callStart},
	{"GET /v1/calls/{id}", []string{Session, Run}, (*Server).callGet},
	{"GET /v1/roles", []string{Session, Page, Run}, (*Server).roleList},
	{"PUT /v1/roles", []string{Session}, (*Server).roleSet},
	{"DELETE /v1/roles/{name}", []string{Session}, (*Server).roleSet},
	{"GET /v1/know/nodes/{id}", knowReaders, (*Server).knowGet},
	{"GET /v1/know/nodes/{id}/describe", knowReaders, (*Server).knowDescribe},
	{"GET /v1/know/nodes/{id}/entries", knowReaders, (*Server).knowEntries},
	{"GET /v1/know/find", knowReaders, (*Server).knowFind},
	{"GET /v1/know/nodes", knowReaders, (*Server).knowList},
	{"GET /v1/know/graph", knowReaders, (*Server).knowGraph},
	{"GET /v1/levels", []string{Session, Page}, (*Server).levels},
	{"POST /v1/know/nodes", []string{Session}, (*Server).knowNew},
	{"PATCH /v1/know/nodes/{id}", []string{Session}, (*Server).knowPatch},
	{"POST /v1/know/nodes/{id}/entries", []string{Session}, (*Server).knowEntry},
	{"PUT /v1/know/edges", []string{Session}, (*Server).knowEdge},
	{"DELETE /v1/know/edges", []string{Session}, (*Server).knowEdge},
	{"POST /v1/know/check", []string{Session}, (*Server).knowCheck},
	{"POST /v1/know/rebuild", []string{Session}, (*Server).knowRebuild},
	{"POST /v1/stop", []string{Session}, (*Server).stop},
	{"POST /v1/start", []string{Session}, (*Server).start},
	{"POST /v1/clear", []string{Session}, (*Server).clear},
	{"GET /v1/id/{id}", []string{Session, Page}, (*Server).idRef},
	{"GET /v1/townhall/stream", []string{Session, Page}, (*Server).townhallStream},
}

// checkRoutes holds the route table to its rule: every route names its callers, all known ones.
func checkRoutes(rs []route) error {
	known := append([]string{Anyone}, all...)
	for _, r := range rs {
		if len(r.callers) == 0 {
			return fmt.Errorf("route %s names no callers", r.pattern)
		}
		for _, caller := range r.callers {
			if !slices.Contains(known, caller) {
				return fmt.Errorf("route %s: unknown caller %q", r.pattern, caller)
			}
		}
	}
	return nil
}

// Handler is the API under /v1 and /health, and the page everywhere else.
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
		m.HandleFunc(rt.pattern, s.guard(rt.callers, func(w http.ResponseWriter, r *http.Request) { rt.handle(s, w, r) }))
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

// reply writes v as JSON.
func (s *Server) reply(w http.ResponseWriter, _ *http.Request, code int, v any) {
	writeJSON(w, code, v)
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
	DatabaseURL string // as the Postgres role pw_core
	AdminURL    string // a Postgres role that may create roles, to ensure pw_core and pw_dbos; optional
	Listen      string // ":8080" in the container, published to 127.0.0.1 only
	Version     string
	Log         *slog.Logger
	Register    func(dbos.Context, *flow.Core) // more workflows (tests)
}

// RunCore ensures the Postgres roles, connects as pw_core, migrates, launches DBOS, and serves the API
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
	repo, err := know.OpenRepo(ctx, pool, filepath.Join(c.Dir, town.KnowledgeDir))
	if err == nil {
		_, err = repo.PickUp(ctx, pool) // the index follows the files: an empty one is built whole
	}
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	core := &flow.Core{Pool: pool, Town: cfg, Know: repo}
	f, err := flow.Launch(ctx, flow.Options{ExecutorID: "core", Pool: pool, Listen: []string{flow.QueueCore, flow.QueueCalls},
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
	if err := core.SyncSchedules(ctx); err != nil { // the watches' schedules follow defs, also after a restore
		c.Log.Warn("watch schedules", "err", err)
	}
	s := &Server{Pool: pool, Tokens: tokens, Log: c.Log, Version: c.Version, Core: core, Town: cfg, Dir: c.Dir, Started: time.Now(),
		DBOS: func() string { return "launched" }}
	s.View = view.New(s, cfg.Name)
	s.View.Key = town.PageKey(tokens[Session])
	core.Decide = s.decide
	core.Waits.Changed = func() { pool.Exec(context.Background(), `select pg_notify('town_changed', 'waits')`) }
	if err := core.RebuildWaits(ctx); err != nil {
		c.Log.Warn("waits", "err", err)
	}
	wctx, stopWaits := context.WithCancel(context.WithoutCancel(ctx))
	go func() { // the cache against DBOS and the index against the files, every minute
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-wctx.Done():
				return
			case <-t.C:
				if _, err := core.CheckWaits(wctx); err != nil {
					c.Log.Warn("waits", "err", err)
				}
				if _, err := repo.PickUp(wctx, pool); err != nil { // hand edits and git pulls
					c.Log.Warn("knowledge", "err", err)
				}
			}
		}
	}()
	return s, func() { stopWaits(); f.Shutdown(); pool.Close() }, nil
}

// ensureRoles creates the town's database if needed and the Postgres roles pw_core and pw_dbos.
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
	if _, err := db.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS pg_trgm"); err != nil {
		return err
	}
	core, err1 := town.ReadSecret(c.Dir, town.DBPasswordFile("pw_core"))
	dbosPW, err2 := town.ReadSecret(c.Dir, town.DBPasswordFile("pw_dbos"))
	if err := errors.Join(err1, err2); err != nil {
		return err
	}
	return store.EnsureRoles(ctx, db, store.Role{Name: "pw_core", Password: core}, store.Role{Name: "pw_dbos", Password: dbosPW})
}
