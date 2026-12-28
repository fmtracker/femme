package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
)

func (s *Server) chartRoutes(router gin.IRoutes) {
	router.GET("/v1/charts/:kind", s.handle(showChart))
}

// chartEntry is an artist, who has no artist, or an album or a track.
type chartEntry struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Artist    *string `json:"artist,omitzero"`
	Plays     int64   `json:"plays"`
	Listeners int64   `json:"listeners"`
}

// showChart answers with what everyone played in the last days.
func showChart(r *Request) error {
	kind, ok := kindNamed(r.Param("kind"))
	if !ok {
		return r.Fail(CodeNotFound, "no such chart")
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	days, ok := intParam(query.Ptr("days"), 7, 1, 30)
	if !ok {
		return r.Fail(CodeInvalidRequest, "days is 1 to 30")
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 100)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 100")
	}
	offset, ok := intParam(query.Ptr("offset"), 0, 0, 1_000_000_000)
	if !ok {
		return r.Fail(CodeInvalidRequest, "offset is 0 or more")
	}
	q := r.App.Queries()
	page := db.ChartsArtistsParams{Days: int32(days), Limit: limit, Offset: offset}
	var items []chartEntry
	switch kind {
	case catalog.Artists:
		rows, failed := q.ChartsArtists(r.Ctx, page)
		items, err = each(rows, func(row db.ChartsArtistsRow) chartEntry { return chartEntry(row) }), failed
	case catalog.Albums:
		rows, failed := q.ChartsAlbums(r.Ctx, db.ChartsAlbumsParams(page))
		items, err = each(rows, func(row db.ChartsAlbumsRow) chartEntry { return chartEntry(row) }), failed
	case catalog.Tracks:
		rows, failed := q.ChartsTracks(r.Ctx, db.ChartsTracksParams(page))
		items, err = each(rows, func(row db.ChartsTracksRow) chartEntry { return chartEntry(row) }), failed
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, itemsJSON[chartEntry]{items})
}
