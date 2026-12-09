package api

// The change stream: one stream says which parts of the town changed (the payload of town_changed:
// work, waits, defs, record), so a page refetches only those.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/asitha-w/pw-town/internal/api/client"
)

// hall is the stream's one LISTEN connection and its subscribers.
type hall struct {
	mu    sync.Mutex      // the streams
	subs  []chan []string // oldest first
	stop  context.CancelFunc
	ready chan struct{}
}

// idRef is GET /v1/id/{id}: what an id the town issued (run-12, watch-3, connection-3) names.
func (s *Server) idRef(w http.ResponseWriter, r *http.Request) {
	x := client.IDRef{ID: strings.ToLower(r.PathValue("id"))}
	if err := s.Pool.QueryRow(r.Context(), `select ref from town.enums where set = 'id' and value = $1 and ref is not null`, x.ID).Scan(&x.Ref); err != nil {
		fail(w, http.StatusNotFound, "no such id: "+x.ID)
		return
	}
	x.Kind = x.ID[:strings.LastIndex(x.ID, "-")]
	s.reply(w, r, http.StatusOK, x)
}

const (
	hallGather  = 300 * time.Millisecond
	hallTick    = 5 * time.Second
	hallStreams = 20
)

func (s *Server) townhallStream(w http.ResponseWriter, r *http.Request) {
	if !SameOrigin(r) {
		fail(w, http.StatusForbidden, "cross-origin stream refused")
		return
	}
	ch := s.subscribe()
	defer s.unsubscribe(ch)
	select {
	case _, ok := <-ch:
		if !ok { // the listener could not listen: say so, the page shows it after 30 s
			fail(w, http.StatusServiceUnavailable, "the core cannot listen for changes")
			return
		}
	default:
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	send := func(event string, parts []string) bool {
		b, _ := json.Marshal(map[string][]string{"parts": parts})
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err == nil && rc.Flush() == nil
	}
	if !send("hello", nil) {
		return
	}
	t := time.NewTicker(hallTick)
	defer t.Stop()
	for {
		select {
		case parts, ok := <-ch:
			if !ok || !send("changed", parts) {
				return
			}
		case <-t.C:
			if !send("tick", nil) {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}

// SameOrigin: a request with no Origin (not a browser) passes; a browser's must be this host.
func SameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host == r.Host && (u.Scheme == "http" || u.Scheme == "https")
}

// subscribe adds a stream, closing the oldest past hallStreams, and starts the one listener with
// the first; it returns once the listener is listening (or after 2 s).
func (s *Server) subscribe() chan []string {
	h := &s.hall
	h.mu.Lock()
	ch := make(chan []string, 8)
	if len(h.subs) >= hallStreams {
		close(h.subs[0])
		h.subs = h.subs[1:]
	}
	h.subs = append(h.subs, ch)
	if h.stop == nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.stop, h.ready = cancel, make(chan struct{})
		go s.listen(ctx, h.ready)
	}
	ready := h.ready
	h.mu.Unlock()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
	}
	return ch
}

func (s *Server) unsubscribe(ch chan []string) {
	h := &s.hall
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.Index(h.subs, ch); i >= 0 {
		h.subs = slices.Delete(h.subs, i, i+1)
	}
	if len(h.subs) == 0 && h.stop != nil {
		h.stop()
		h.stop = nil
	}
}

// listen holds one LISTEN town_changed connection while any stream is open; notices are gathered
// for hallGather and sent to every stream as the parts they change. When the connection breaks
// every stream ends, and the browsers' EventSource reconnects.
func (s *Server) listen(ctx context.Context, ready chan struct{}) {
	defer s.endStreams(ctx)
	conn, err := s.Pool.Acquire(ctx)
	if err != nil {
		return
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "listen town_changed"); err != nil {
		return
	}
	defer conn.Exec(context.Background(), "unlisten town_changed")
	close(ready)
	pending := map[string]bool{}
	var flushAt time.Time
	for {
		wait := time.Hour
		if len(pending) > 0 {
			wait = time.Until(flushAt)
		}
		wctx, cancel := context.WithTimeout(ctx, wait)
		n, err := conn.Conn().WaitForNotification(wctx)
		cancel()
		switch {
		case err == nil:
			if len(pending) == 0 {
				flushAt = time.Now().Add(hallGather)
			}
			pending[n.Payload] = true
		case ctx.Err() != nil || wctx.Err() == nil:
			return // stopped, or the connection broke
		case len(pending) > 0:
			s.broadcast(pending)
			pending = map[string]bool{}
		}
	}
}

// endStreams closes every stream of a listener that failed (not one stopped with its last stream).
func (s *Server) endStreams(ctx context.Context) {
	h := &s.hall
	h.mu.Lock()
	defer h.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	for _, ch := range h.subs {
		close(ch)
	}
	h.stop()
	h.subs, h.stop = nil, nil
}

func (s *Server) broadcast(pending map[string]bool) {
	parts := make([]string, 0, len(pending))
	for p := range pending {
		parts = append(parts, p)
	}
	slices.Sort(parts)
	s.snap.stale.Store(true) // the next read rebuilds
	h := &s.hall
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs {
		select {
		case ch <- parts:
		default: // a slow stream misses a notice; its next tick refetches
		}
	}
}
