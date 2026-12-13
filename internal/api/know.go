package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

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
	s.knowDo(w, r, func(ctx context.Context) (any, error) { return s.Levels(ctx) })
}

// Levels is each playbook's standing from the record (flow.Standing): pw list playbook and the page.
func (s *Server) Levels(ctx context.Context) ([]client.Level, error) {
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
}

// The write routes take only the session's token, whose writer is human; producers write
// through internal/know inside the core. Every write is one commit by the one writer (know.Repo).

var session = know.Who{Writer: know.Human, Via: "session"}

// knowWrite runs f as one write of the session, a commit whose message is what.
func (s *Server) knowWrite(ctx context.Context, what string, f func(tx pgx.Tx) error) error {
	return s.Core.Know.Write(ctx, s.Pool, session, what, f)
}

func (s *Server) knowNew(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (n any, err error) {
		in, err := decode[client.KnowNew](r)
		if err != nil {
			return nil, err
		}
		return n, s.knowWrite(ctx, "new "+in.Type+"/"+in.Slug, func(tx pgx.Tx) (err error) {
			n, err = know.Create(ctx, tx, know.Human, in)
			return err
		})
	})
}

// knowPatch changes a node; reviewed (true or false) on a playbook is the review of its current
// version, after the rest of the change: the operator editing and approving at once.
func (s *Server) knowPatch(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (n any, err error) {
		p, err := decode[client.KnowPatch](r)
		if err != nil {
			return nil, err
		}
		rv, review := p.Fields["reviewed"]
		on, ok := rv.(bool)
		if review && !ok {
			return nil, fmt.Errorf("%w: reviewed is true or false", know.ErrInvalid)
		}
		delete(p.Fields, "reviewed")
		id := r.PathValue("id")
		return n, s.knowWrite(ctx, "set "+id, func(tx pgx.Tx) (err error) {
			if len(p.Fields) > 0 || p.Title != nil || p.State != nil || !review {
				if n, err = know.Update(ctx, tx, know.Human, id, p); err != nil {
					return err
				}
			}
			if review {
				if err = know.Review(ctx, tx, id, on); err == nil {
					n, err = know.Get(ctx, tx, id)
				}
			}
			return err
		})
	})
}

func (s *Server) knowEntry(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (e any, err error) {
		in, err := decode[client.KnowEntryIn](r)
		if err != nil {
			return nil, err
		}
		return e, s.knowWrite(ctx, in.Section+" on "+r.PathValue("id"), func(tx pgx.Tx) (err error) {
			e, err = know.AddEntry(ctx, tx, know.Human, r.PathValue("id"), in)
			return err
		})
	})
}

// knowEdge: PUT /v1/know/edges adds the edge in the body, DELETE removes it.
func (s *Server) knowEdge(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (out any, err error) {
		e, err := decode[client.KnowEdge](r)
		if err != nil {
			return nil, err
		}
		verb := map[bool]string{true: "link ", false: "unlink "}[r.Method == http.MethodPut]
		return out, s.knowWrite(ctx, verb+e.Src+" "+e.Rel+" "+e.Dst, func(tx pgx.Tx) (err error) {
			out, err = know.Link(ctx, tx, know.Human, e, r.Method == http.MethodPut)
			return err
		})
	})
}

// knowCheck is POST /v1/know/check (pw know check): pick up the files that changed now, and say
// which do not validate.
func (s *Server) knowCheck(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		out, err := s.Core.Know.PickUp(ctx, s.Pool)
		out.Problems = s.Core.Know.Problems()
		return out, err
	})
}

// knowRebuild is POST /v1/know/rebuild (pw know rebuild): the index read again from the files alone.
func (s *Server) knowRebuild(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		out, err := s.Core.Know.Rebuild(ctx, s.Pool)
		out.Problems = s.Core.Know.Problems()
		return out, err
	})
}

// knowFind: GET /v1/know/find?q=&type=&stage=&priority=&limit=&since= ranks nodes for the words.
func (s *Server) knowFind(w http.ResponseWriter, r *http.Request) {
	s.knowDo(w, r, func(ctx context.Context) (any, error) {
		q := r.URL.Query()
		p, _ := strconv.Atoi(q.Get("priority"))
		n, _ := strconv.Atoi(q.Get("limit"))
		return know.Find(ctx, s.Pool, client.KnowFind{Q: q.Get("q"), Type: q.Get("type"), Stage: q.Get("stage"), Priority: p, Limit: n, Since: q.Get("since"), Folded: q.Get("folded") != ""})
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
