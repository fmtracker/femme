package api

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/taste"
)

func (s *Server) discoveryRoutes(router gin.IRoutes) {
	router.GET("/v1/me/neighbours", s.handle(listNeighbours))
	router.GET("/v1/me/recommendations", s.handle(listRecommendations))
	router.GET("/v1/users/:username/similarity", s.handle(showSimilarity))
	router.GET("/v1/genres", s.handle(listGenres))
	router.GET("/v1/genres/:id", s.handle(showGenre))
}

type neighbourJSON struct {
	Username      string   `json:"username"`
	DisplayName   *string  `json:"display_name"`
	Avatar        *string  `json:"avatar"`
	SharedTaste   float64  `json:"shared_taste"`
	SharedArtists []string `json:"shared_artists"`
	SharedGenres  []string `json:"shared_genres"`
}

func listNeighbours(r *Request) error {
	caller, err := r.Require(auth.AccessPrivate)
	if err != nil || caller == nil {
		return err
	}
	rows, err := r.App.Queries().DiscoveryNeighbours(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, each(rows, func(row db.DiscoveryNeighboursRow) neighbourJSON { return neighbourJSON(row) }))
}

func showSimilarity(r *Request) error {
	caller, err := r.Require(auth.AccessRead)
	if err != nil || caller == nil {
		return err
	}
	other, err := loadVisibleUser(r)
	if err != nil || other == nil {
		return err
	}
	q := r.App.Queries()
	isPrivate := other.IsPrivate
	if !isPrivate {
		isPrivate, err = q.DiscoveryIsPrivate(r.Ctx, caller.UserID)
		if errors.Is(err, pgx.ErrNoRows) {
			isPrivate, err = true, nil
		}
		if err != nil {
			return err
		}
	}
	if isPrivate {
		return r.Fail(CodeNotFound, "no such user")
	}
	percent, err := taste.Similarity(r.Ctx, q, caller.UserID, other.ID)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		Username    string   `json:"username"`
		SharedTaste *float64 `json:"shared_taste"`
	}{other.Username, percent})
}

type recommendedItem struct {
	ID     int64   `json:"id"`
	Name   string  `json:"name"`
	Artist *string `json:"artist,omitzero"`
}

type recommendation struct {
	Item          recommendedItem `json:"item"`
	Score         float64         `json:"score"`
	BecauseGenres []string        `json:"because_genres"`
}

func listRecommendations(r *Request) error {
	caller, err := r.Require(auth.AccessPrivate)
	if err != nil || caller == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	kind, _ := query.Get("kind")
	if kind != "artists" && kind != "tracks" {
		return r.Fail(CodeInvalidRequest, "kind is artists or tracks")
	}
	limit, ok := intParam(query.Ptr("limit"), 20, 1, 100)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 100")
	}

	q := r.App.Queries()
	ready, err := q.DiscoveryIsReady(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	status := "not_enough_data"
	var rows []db.DiscoveryArtistsRow
	if ready {
		status = "ready"
		page := db.DiscoveryArtistsParams{UserID: caller.UserID, Limit: limit}
		if kind == "artists" {
			rows, err = q.DiscoveryArtists(r.Ctx, page)
		} else {
			tracks, failed := q.DiscoveryTracks(r.Ctx, db.DiscoveryTracksParams(page))
			rows, err = each(tracks, func(row db.DiscoveryTracksRow) db.DiscoveryArtistsRow { return db.DiscoveryArtistsRow(row) }), failed
		}
		if err != nil {
			return err
		}
	}
	return r.JSON(http.StatusOK, struct {
		Status string           `json:"status"`
		Items  []recommendation `json:"items"`
	}{status, each(rows, func(row db.DiscoveryArtistsRow) recommendation {
		return recommendation{recommendedItem{row.ID, row.Name, row.Artist}, row.Score, row.BecauseGenres}
	})})
}

func listGenres(r *Request) error {
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
	}
	offset, ok := intParam(query.Ptr("offset"), 0, 0, 1_000_000)
	if !ok {
		return r.Fail(CodeInvalidRequest, "offset is 0 or more")
	}
	name, _ := query.Get("q")
	if !utf8.ValidString(name) || strings.Contains(name, "\x00") {
		return r.Fail(CodeInvalidRequest, "q is not text")
	}
	found, err := r.App.Queries().DiscoveryGenres(r.Ctx, db.DiscoveryGenresParams{Q: name, Limit: limit, Offset: offset})
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		Genres []namedItem `json:"genres"`
	}{each(found, func(row db.DiscoveryGenresRow) namedItem { return namedItem(row) })})
}

type genreArtist struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Plays int64  `json:"plays"`
}

type relatedGenre struct {
	ID    int64   `json:"id"`
	Name  string  `json:"name"`
	Score float64 `json:"score"`
}

func showGenre(r *Request) error {
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such genre")
	}
	q := r.App.Queries()
	info, err := q.DiscoveryGenre(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such genre")
	}
	if err != nil {
		return err
	}
	top, err := q.DiscoveryGenreArtists(r.Ctx, id)
	if err != nil {
		return err
	}
	related, err := q.DiscoveryRelatedGenres(r.Ctx, id)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		ID         int64          `json:"id"`
		Name       string         `json:"name"`
		TopArtists []genreArtist  `json:"top_artists"`
		Related    []relatedGenre `json:"related"`
	}{
		info.ID, info.Name,
		each(top, func(row db.DiscoveryGenreArtistsRow) genreArtist { return genreArtist(row) }),
		each(related, func(row db.DiscoveryRelatedGenresRow) relatedGenre { return relatedGenre(row) }),
	})
}
