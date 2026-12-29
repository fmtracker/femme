package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/loves"
)

func (s *Server) loveRoutes(router gin.IRoutes) {
	router.PUT("/v1/me/loves/:kind/:id", s.handle(setLoved(true)))
	router.DELETE("/v1/me/loves/:kind/:id", s.handle(setLoved(false)))
	router.GET("/v1/users/:username/loves", s.handle(listLoves))
}

func setLoved(loved bool) handler {
	return func(r *Request) error {
		caller, err := r.Require(auth.AccessScrobble)
		if err != nil || caller == nil {
			return err
		}
		kind, ok := kindNamed(r.Param("kind"))
		if !ok {
			return r.Fail(CodeNotFound, "only artists, albums and tracks can be loved")
		}
		id, ok := r.ID("id")
		if !ok {
			return r.Fail(CodeNotFound, "no such item")
		}
		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		done, err := loves.Set(r.Ctx, conn, caller.UserID, kind, id, loved, nil)
		if err != nil {
			return err
		}
		if !done {
			return r.Fail(CodeNotFound, "no such item")
		}
		r.Status(http.StatusNoContent)
		return nil
	}
}

func listLoves(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	name, _ := query.Get("kind")
	kind, ok := kindNamed(name)
	if !ok {
		return r.Fail(CodeInvalidRequest, "kind is artists, albums or tracks")
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
	}
	before, ok := cursorParam(query.Ptr("before"))
	if !ok {
		return r.Fail(CodeInvalidRequest, "invalid cursor")
	}

	// One extra row tells whether another page exists.
	rows, err := lovesPage(r.Ctx, r.App.Queries(), kind, db.ApiLovesTracksParams{UserID: user.ID, Before: before.at, BeforeID: before.id, Most: limit + 1})
	if err != nil {
		return err
	}
	hidden, err := r.conceals(user, "loved")
	if err != nil {
		return err
	}
	if hidden {
		rows = nil
	}
	type entry struct {
		ID      int64   `json:"id"`
		Name    string  `json:"name"`
		Artist  *string `json:"artist"`
		LovedAt int64   `json:"loved_at"`
	}
	var answer struct {
		Items []entry `json:"items"`
		Next  *string `json:"next"`
	}
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		answer.Next = cursorAt(last.LovedAt, last.ID)
	}
	answer.Items = make([]entry, len(rows))
	for i, row := range rows {
		answer.Items[i] = entry{ID: row.ID, Name: row.Name, Artist: row.Artist, LovedAt: row.LovedAt.Unix()}
	}
	return r.JSON(http.StatusOK, answer)
}

func lovesPage(ctx context.Context, q *db.Queries, kind catalog.Kind, page db.ApiLovesTracksParams) ([]db.ApiLovesTracksRow, error) {
	var out []db.ApiLovesTracksRow
	switch kind {
	case catalog.Artists:
		rows, err := q.ApiLovesArtists(ctx, db.ApiLovesArtistsParams(page))
		for _, row := range rows {
			out = append(out, db.ApiLovesTracksRow(row))
		}
		return out, err
	case catalog.Albums:
		rows, err := q.ApiLovesAlbums(ctx, db.ApiLovesAlbumsParams(page))
		for _, row := range rows {
			out = append(out, db.ApiLovesTracksRow(row))
		}
		return out, err
	}
	return q.ApiLovesTracks(ctx, page)
}
