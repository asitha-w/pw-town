package api

import (
	"net/http"
	"strings"

	"github.com/asitha-w/pw-town/internal/flow"
)

// threadTheme files a Thread under a theme by the overseer's hand: the theme workflow never
// changes it after. An empty theme gives the Thread back to the theme workflow.
func (s *Server) threadTheme(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct{ Theme string }](r)
	th := strings.TrimSpace(in.Theme)
	if err == nil && th != "" {
		err = flow.CheckTheme(th)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	id := r.PathValue("id")
	tag, err := s.Pool.Exec(r.Context(), `update town.threads set theme = nullif($2, ''),
		theme_by = case when $2 = '' then null else 'overseer' end where id = $1`, id, th)
	if err != nil || tag.RowsAffected() == 0 {
		fail(w, http.StatusNotFound, "no thread "+id)
		return
	}
	t, _ := s.getThread(r.Context(), id)
	s.reply(w, r, http.StatusOK, t)
}

// themesRename renames a theme on every Thread that has it; the new name is the overseer's.
func (s *Server) themesRename(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct{ From, To string }](r)
	to := strings.TrimSpace(in.To)
	if err == nil {
		err = flow.CheckTheme(to)
	}
	if err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	tag, err := s.Pool.Exec(r.Context(), `update town.threads set theme = $2, theme_by = 'overseer' where theme = $1`, in.From, to)
	if err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.reply(w, r, http.StatusOK, map[string]any{"from": in.From, "to": to, "threads": tag.RowsAffected()})
}

// themesSort starts a theme run over every open Thread without a theme.
func (s *Server) themesSort(w http.ResponseWriter, r *http.Request) {
	var n int
	if err := s.Pool.QueryRow(r.Context(), `select count(*) from town.threads where theme is null and gone_at is null and not standing`).Scan(&n); err != nil {
		fail(w, http.StatusInternalServerError, err.Error())
		return
	}
	id := ""
	if n > 0 {
		var err error
		if id, err = s.Core.StartThemes(); err != nil {
			fail(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	s.reply(w, r, http.StatusAccepted, map[string]any{"workflow": id, "threads": n})
}
