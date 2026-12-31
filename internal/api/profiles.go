package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) profileRoutes(router gin.IRoutes) {
	router.PUT("/v1/me/avatar", s.handle(setPicture(profiles.Avatar)))
	router.DELETE("/v1/me/avatar", s.handle(removePicture(profiles.Avatar)))
	router.PUT("/v1/me/banner", s.handle(setPicture(profiles.Banner)))
	router.DELETE("/v1/me/banner", s.handle(removePicture(profiles.Banner)))
	router.PUT("/v1/me/background", s.handle(setPicture(profiles.Behind)))
	router.DELETE("/v1/me/background", s.handle(removePicture(profiles.Behind)))
	router.GET("/v1/users/:username/shouts", s.handle(listShouts))
	router.POST("/v1/users/:username/shouts", s.handle(shout))
	router.DELETE("/v1/shouts/:id", s.handle(deleteShout))
}

// setPicture stores the body, which is the image itself.
func setPicture(picture profiles.Picture) handler {
	return func(r *Request) error {
		caller, err := r.Require(auth.AccessSession)
		if err != nil || caller == nil {
			return err
		}
		return r.storeOwnPicture(caller.UserID, picture)
	}
}

func (r *Request) storeOwnPicture(userID int64, picture profiles.Picture) error {
	values := r.App.Values()
	if !values.Pictures {
		return r.TurnedOff("new pictures")
	}
	outcome, err := profiles.Set(r.Ctx, r.App, userID, picture, r.Body())
	if err != nil {
		return err
	}
	switch outcome {
	case profiles.NotImage:
		return r.Fail(CodeInvalidRequest, "send a JPEG, PNG, WebP or GIF image")
	case profiles.TooLarge:
		return r.Fail(CodeInvalidRequest, "a picture is at most %d KB", values.PictureBytes/1024)
	case profiles.Unavailable:
		return r.Fail(CodeInternal, "images cannot be stored right now, try again later")
	case profiles.TooMany:
		return r.Fail(CodeRateLimited, "at most %d new pictures an hour, try again later", values.PicturesPerHour)
	}
	r.Status(http.StatusNoContent)
	return nil
}

func removePicture(picture profiles.Picture) handler {
	return func(r *Request) error {
		caller, err := r.Require(auth.AccessSession)
		if err != nil || caller == nil {
			return err
		}
		if err := r.App.Queries().ProfilesRemovePicture(r.Ctx, db.ProfilesRemovePictureParams{UserID: caller.UserID, Kind: string(picture)}); err != nil {
			return err
		}
		r.Status(http.StatusNoContent)
		return nil
	}
}

// person is a user in a list.
type person struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
	Avatar      *string `json:"avatar"`
}

// shoutItem is the album or track a shout carries.
type shoutItem struct {
	Kind   catalog.Kind `json:"kind"`
	ID     int64        `json:"id"`
	Title  string       `json:"title"`
	Artist namedItem    `json:"artist"`
}

func newShoutItem(albumID, trackID *int64, title *string, artistID *int64, artist *string) *shoutItem {
	if title == nil || artistID == nil || artist == nil {
		return nil
	}
	item := shoutItem{Title: *title, Artist: namedItem{ID: *artistID, Name: *artist}}
	if trackID != nil {
		item.Kind, item.ID = catalog.Tracks, *trackID
	} else {
		item.Kind, item.ID = catalog.Albums, *albumID
	}
	return &item
}

type shoutJSON struct {
	ID        int64      `json:"id"`
	Author    person     `json:"author"`
	Body      string     `json:"body"`
	Item      *shoutItem `json:"item"`
	CreatedAt int64      `json:"created_at"`
}

func newShoutJSON(row db.ProfilesShoutsRow) shoutJSON {
	return shoutJSON{ID: row.ID, Author: person{row.Username, row.DisplayName, row.Avatar}, Body: row.Body, CreatedAt: row.CreatedAt,
		Item: newShoutItem(row.AlbumID, row.TrackID, row.ItemTitle, row.ItemArtistID, row.ItemArtist)}
}

// listShouts answers newest first. What a private user wrote shows only to that user, as nobody else
// may know there is one.
func listShouts(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 20, 1, 100)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 100")
	}
	before, ok := intParam(query.Ptr("before"), math.MaxInt64, 1, math.MaxInt64)
	if !ok {
		return r.Fail(CodeInvalidRequest, "invalid cursor")
	}
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	// One extra row tells whether another page exists.
	rows, err := r.App.Queries().ProfilesShouts(r.Ctx, db.ProfilesShoutsParams{ProfileID: user.ID, Viewer: viewer(caller), Before: before, Most: limit + 1})
	if err != nil {
		return err
	}
	hidden, err := r.conceals(user, "shouts")
	if err != nil {
		return err
	}
	if hidden {
		rows = nil
	}
	var next *int64
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		next = &rows[limit-1].ID
	}
	items := make([]shoutJSON, len(rows))
	for i, row := range rows {
		items[i] = newShoutJSON(row)
	}
	return r.JSON(http.StatusOK, struct {
		Items []shoutJSON `json:"items"`
		Next  *int64      `json:"next"`
	}{items, next})
}

func shout(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	values := r.App.Values()
	if !values.Shouts {
		return r.TurnedOff("new shouts")
	}
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	closed, err := r.conceals(user, "shouts")
	if err != nil {
		return err
	}
	if closed {
		return r.Fail(CodeForbidden, "this profile takes no shouts")
	}
	var sent struct {
		Body string `json:"body"`
		Item *struct {
			Kind catalog.Kind `json:"kind"`
			ID   int64        `json:"id"`
		} `json:"item" femme:"optional"`
	}
	if !r.Parse(&sent) || sent.Item != nil && sent.Item.Kind != catalog.Albums && sent.Item.Kind != catalog.Tracks {
		return r.Fail(CodeInvalidRequest, "expected body, and optionally an item with the kind albums or tracks and an id")
	}
	body, ok := text.CleanBlock(sent.Body, int(values.ShoutLength))
	if !ok || body == "" && sent.Item == nil {
		return r.Fail(CodeInvalidRequest, "a shout is 1 to %d characters", values.ShoutLength)
	}
	q := r.App.Queries()
	count, err := auth.Hit(r.Ctx, q, fmt.Sprintf("shout:%d", caller.UserID), 60*60)
	if err != nil {
		return err
	}
	if uint32(count) > values.ShoutsPerHour {
		return r.Fail(CodeRateLimited, "at most %d shouts an hour, try again later", values.ShoutsPerHour)
	}
	params := db.ProfilesShoutParams{ProfileID: user.ID, AuthorID: caller.UserID, Body: body}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q = db.New(tx)
	if sent.Item != nil {
		id, err := holdItem(r.Ctx, q, caller.UserID, sent.Item.Kind, sent.Item.ID)
		if err != nil {
			return err
		}
		if id == nil {
			return r.Fail(CodeNotFound, "no such album or track")
		}
		if sent.Item.Kind == catalog.Tracks {
			params.TrackID = id
		} else {
			params.AlbumID = id
		}
	}
	row, err := q.ProfilesShout(r.Ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeForbidden, "a private profile cannot shout at others, who would not see it")
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, newShoutJSON(db.ProfilesShoutsRow(row)))
}

// holdItem returns the id an album or track has now, and keeps it until the transaction ends: a merge
// waits, and takes along what then refers to it. Nil when there is none.
func holdItem(ctx context.Context, q *db.Queries, userID int64, kind catalog.Kind, askedID int64) (*int64, error) {
	id, err := corrections.Current(ctx, q, userID, kind, askedID)
	if err != nil || id == nil {
		return nil, err
	}
	var held int64
	if kind == catalog.Tracks {
		held, err = q.PinsHoldTrack(ctx, *id)
	} else {
		held, err = q.PinsHoldAlbums(ctx, []int64{*id})
	}
	if err != nil || held == 0 {
		return nil, err
	}
	return id, nil
}

// deleteShout is for who wrote it and whose profile it is on.
func deleteShout(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such shout")
	}
	deleted, err := r.App.Queries().ProfilesDeleteShout(r.Ctx, db.ProfilesDeleteShoutParams{ID: id, UserID: caller.UserID})
	if err != nil {
		return err
	}
	if deleted != 1 {
		return r.Fail(CodeNotFound, "no such shout")
	}
	r.Status(http.StatusNoContent)
	return nil
}
