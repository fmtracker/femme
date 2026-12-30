package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) eraRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username/eras", s.handle(listEras))
	router.POST("/v1/me/eras", s.handle(addEra))
	router.PUT("/v1/me/eras/:id", s.handle(changeEra))
	router.DELETE("/v1/me/eras/:id", s.handle(deleteEra))
	router.PUT("/v1/me/eras/:id/banner", s.handle(setEraBanner))
	router.DELETE("/v1/me/eras/:id/banner", s.handle(removeEraBanner))
}

const (
	maxEras     = 30
	maxEraTitle = 60
)

// listEras answers latest first. The days are those of the time zone asked for.
func listEras(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	span, err := statsRange(r)
	if err != nil || span == nil {
		return err
	}
	type album struct {
		ID     int64     `json:"id"`
		Title  string    `json:"title"`
		Artist namedItem `json:"artist"`
	}
	type era struct {
		ID     int64   `json:"id"`
		Title  string  `json:"title"`
		Note   *string `json:"note"`
		From   string  `json:"from"`
		To     *string `json:"to"`
		Color  *string `json:"color"`
		Banner *string `json:"banner"`
		Plays  int64   `json:"plays"`
		Albums []album `json:"albums"`
	}
	items := []era{}
	hidden, err := r.conceals(user, "eras")
	if err != nil {
		return err
	}
	if !hidden {
		q := r.App.Queries()
		rows, err := q.ErasOf(r.Ctx, db.ErasOfParams{UserID: user.ID, Tz: span.TZ})
		if err != nil {
			return err
		}
		found, err := q.ErasAlbums(r.Ctx, db.ErasAlbumsParams{UserID: user.ID, Tz: span.TZ})
		if err != nil {
			return err
		}
		albums := map[int64][]album{}
		for _, row := range found {
			albums[row.EraID] = append(albums[row.EraID], album{row.ID, row.Title, namedItem{ID: row.ArtistID, Name: row.Artist}})
		}
		for _, row := range rows {
			top := albums[row.ID]
			if top == nil {
				top = []album{}
			}
			items = append(items, era{row.ID, row.Title, row.Note, row.FromDay, row.ToDay, row.Color, row.Banner, row.Plays, top})
		}
	}
	return r.JSON(http.StatusOK, itemsJSON[era]{items})
}

type eraBody struct {
	Title string  `json:"title"`
	Note  *string `json:"note" femme:"optional"`
	From  string  `json:"from"`
	To    *string `json:"to" femme:"optional"`
	Color *string `json:"color" femme:"optional"`
}

// parseEra reads the body as it is stored. It answers the request itself and returns nil when
// something is wrong.
func (r *Request) parseEra() (*eraBody, error) {
	var body eraBody
	if !r.Parse(&body) {
		return nil, r.Fail(CodeInvalidRequest, "expected title and from, and optionally to, note and color")
	}
	var ok bool
	if body.Title, ok = text.CleanLine(body.Title, maxEraTitle); !ok || body.Title == "" {
		return nil, r.Fail(CodeInvalidRequest, "a title is 1 to %d characters", maxEraTitle)
	}
	if body.Note != nil {
		note, ok := text.CleanBlock(*body.Note, maxNote)
		if !ok {
			return nil, r.Fail(CodeInvalidRequest, "a note is at most %d characters", maxNote)
		}
		if body.Note = &note; note == "" {
			body.Note = nil
		}
	}
	from, err := time.Parse(time.DateOnly, body.From)
	to := from
	if err == nil && body.To != nil {
		to, err = time.Parse(time.DateOnly, *body.To)
	}
	if err != nil || from.Year() < 1900 {
		return nil, r.Fail(CodeInvalidRequest, "from and to are days such as 2026-03-29")
	}
	if to.Before(from) {
		return nil, r.Fail(CodeInvalidRequest, "an era ends on the day it begins or later")
	}
	if body.Color != nil {
		color, ok := text.CleanColor(*body.Color)
		if !ok {
			return nil, r.Fail(CodeInvalidRequest, colorRule)
		}
		body.Color = &color
	}
	return &body, nil
}

func addEra(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	era, err := r.parseEra()
	if err != nil || era == nil {
		return err
	}
	id, err := r.App.Queries().ErasAdd(r.Ctx, db.ErasAddParams{
		UserID: caller.UserID, Title: era.Title, Note: era.Note, FromDay: era.From, ToDay: era.To, Color: era.Color, Most: maxEras,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeInvalidRequest, "a profile has at most %d eras", maxEras)
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, struct {
		ID int64 `json:"id"`
	}{id})
}

// eraDone answers for a change of the caller's own eras, by how many there were with the id.
func (r *Request) eraDone(changed int64, err error) error {
	if err != nil {
		return err
	}
	if changed == 0 {
		return r.Fail(CodeNotFound, "no such era")
	}
	r.Status(http.StatusNoContent)
	return nil
}

func changeEra(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such era")
	}
	era, err := r.parseEra()
	if err != nil || era == nil {
		return err
	}
	return r.eraDone(r.App.Queries().ErasChange(r.Ctx, db.ErasChangeParams{
		ID: id, UserID: caller.UserID, Title: era.Title, Note: era.Note, FromDay: era.From, ToDay: era.To, Color: era.Color,
	}))
}

func deleteEra(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such era")
	}
	return r.eraDone(r.App.Queries().ErasDelete(r.Ctx, db.ErasDeleteParams{ID: id, UserID: caller.UserID}))
}

// ownEraBanner returns the caller and the picture of the era in the path. It answers the request
// itself and returns nil when it is not one of the caller's.
func (r *Request) ownEraBanner() (*auth.Identity, profiles.Picture, error) {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return nil, "", err
	}
	id, ok := r.ID("id")
	if ok {
		if ok, err = r.App.Queries().ErasOwns(r.Ctx, db.ErasOwnsParams{ID: id, UserID: caller.UserID}); err != nil {
			return nil, "", err
		}
	}
	if !ok {
		return nil, "", r.Fail(CodeNotFound, "no such era")
	}
	return caller, profiles.Picture(fmt.Sprintf("era-%d", id)), nil
}

func setEraBanner(r *Request) error {
	caller, picture, err := r.ownEraBanner()
	if err != nil || caller == nil {
		return err
	}
	return r.storeOwnPicture(caller.UserID, picture)
}

func removeEraBanner(r *Request) error {
	caller, picture, err := r.ownEraBanner()
	if err != nil || caller == nil {
		return err
	}
	if err := r.App.Queries().ProfilesRemovePicture(r.Ctx, db.ProfilesRemovePictureParams{UserID: caller.UserID, Kind: string(picture)}); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}
