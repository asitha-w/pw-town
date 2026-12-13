package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/asitha-w/pw-town/internal/api/client"
	"github.com/asitha-w/pw-town/internal/flow"
	"github.com/asitha-w/pw-town/internal/know"
)

// knowDo answers with what f returns, or with the status its error calls for: someone else's
// field 403, a bad request 400, an unknown node 404, an existing or changed node 409.
func (s *Server) knowDo(w http.ResponseWriter, r *http.Request, f func(ctx context.Context) (any, error)) {
	v, err := f(r.Context())
	code := http.StatusOK
	switch {
	case err == nil:
		s.reply(w, r, code, v)
		return
	case errors.Is(err, know.ErrNotOwner):
		code = http.StatusForbidden
	case errors.Is(err, know.ErrUndeclared), errors.Is(err, know.ErrInvalid), errors.Is(err, know.ErrBadType):
		code = http.StatusBadRequest
	case errors.Is(err, know.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, know.ErrConflict):
		code = http.StatusConflict
	default:
		if s.Log != nil {
			s.Log.Error("know", "path", r.URL.Path, "err", err)
		}
		fail(w, http.StatusInternalServerError, "knowledge write or read failed; see the core's log")
		return
	}
	fail(w, code, err.Error())
}

// decode reads a JSON body of at most 1 MiB into v.
func decode[T any](r *http.Request) (v T, err error) {
	if err = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&v); err != nil {
		err = fmt.Errorf("%w: body: %v", know.ErrInvalid, err)
	}
	return v, err
}

func (s *Server) knowGet(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) { return know.Get(ctx, s.Pool, r.PathValue("id")) })
}

func (s *Server) knowDescribe(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) { return know.Describe(ctx, s.Pool, r.PathValue("id")) })
}

// knowEntries: GET /v1/know/nodes/{id}/entries?section=log&n=20 (n 0 or absent: all).
func (s *Server) knowEntries(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		return know.Entries(ctx, s.Pool, r.PathValue("id"), r.URL.Query().Get("section"), n)
	})
}

// levels is GET /v1/levels: each playbook's level at its current version, and the evidence
// (docs/design/levels.md).
func (s *Server) levels(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		ids, err := collect[struct{ ID string }](ctx, s, `select id from knowledge.nodes where type = 'playbook' and fields->>'folded_into' is null order by id`)
		out := []client.Level{}
		for _, id := range ids {
			lv, err := flow.Standing(ctx, s.Pool, s.Town, id.ID, "")
			if err != nil {
				return nil, err
			}
			out = append(out, lv)
		}
		return out, err
	})
}

// The write routes take only the session's token, whose writer is human; producers
// write through internal/know inside the core (intake) as producer:<watch>.

func (s *Server) knowNew(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		in, err := decode[client.KnowNew](r)
		if err != nil {
			return nil, err
		}
		return know.Create(ctx, s.Pool, know.Human, in)
	})
}

func (s *Server) knowPatch(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		p, err := decode[client.KnowPatch](r)
		if err != nil {
			return nil, err
		}
		return know.Update(ctx, s.Pool, know.Human, r.PathValue("id"), p)
	})
}

func (s *Server) knowEntry(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		in, err := decode[client.KnowEntryIn](r)
		if err != nil {
			return nil, err
		}
		return know.AddEntry(ctx, s.Pool, know.Human, r.PathValue("id"), in)
	})
}

// knowEdge: PUT /v1/know/edges adds the edge in the body, DELETE removes it.
func (s *Server) knowEdge(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		e, err := decode[client.KnowEdge](r)
		if err != nil {
			return nil, err
		}
		return know.Link(ctx, s.Pool, know.Human, e, r.Method == http.MethodPut)
	})
}

// knowFind: GET /v1/know/find?q=&type=&stage=&priority=&limit=&since= ranks nodes for the words.
// Words only until the embed service runs.
func (s *Server) knowFind(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		q := r.URL.Query()
		p, _ := strconv.Atoi(q.Get("priority"))
		n, _ := strconv.Atoi(q.Get("limit"))
		return know.Find(ctx, s.Pool, client.KnowFind{Q: q.Get("q"), Type: q.Get("type"), Stage: q.Get("stage"), Priority: p, Limit: n, Since: q.Get("since"), Folded: q.Get("folded") != ""}, nil)
	})
}

// knowList: GET /v1/know/nodes?type=&stage=&limit= (newest change first, at most 500).
func (s *Server) knowList(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		q := r.URL.Query()
		n, _ := strconv.Atoi(q.Get("limit"))
		return know.List(ctx, s.Pool, q.Get("type"), q.Get("stage"), n)
	})
}

// knowDump is GET /v1/know/dump (pw know dump): the knowledge schema as pg_dump's COPY blocks.
func (s *Server) knowDump(w http.ResponseWriter, r *http.Request) {
	var b bytes.Buffer
	if err := know.Dump(r.Context(), s.Pool, &b); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(b.Bytes())
}

// knowLoad is POST /v1/know/load (pw know load): a dump's text, loaded in one transaction.
func (s *Server) knowLoad(w http.ResponseWriter, r *http.Request) {
	var in struct {
		File    string `json:"file"`
		Replace bool   `json:"replace"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<20)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "body: "+err.Error())
		return
	}
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		return know.Load(ctx, s.Pool, strings.NewReader(in.File), in.Replace)
	})
}
