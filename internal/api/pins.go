package api

// Pins are what someone puts on their profile: a shelf of albums and one track, each with a few
// words about it.

import (
	"errors"
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) pinRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username/pins", s.handle(showPins))
	router.PUT("/v1/me/pins", s.handle(setPins))
}

const (
	maxPinnedAlbums = 12
	maxNote         = 300
)

func showPins(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	type artist struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	type album struct {
		ID     int64   `json:"id"`
		Title  string  `json:"title"`
		Artist artist  `json:"artist"`
		Note   *string `json:"note"`
	}
	type track struct {
		ID      int64   `json:"id"`
		Title   string  `json:"title"`
		Artist  artist  `json:"artist"`
		Note    *string `json:"note"`
		Plays   int64   `json:"plays"`
		FirstAt *int64  `json:"first_at"`
	}
	var answer struct {
		Albums []album `json:"albums"`
		Track  *track  `json:"track"`
	}
	q := r.App.Queries()
	rows, err := q.PinsAlbums(r.Ctx, user.ID)
	if err != nil {
		return err
	}
	shelfHidden, err := r.conceals(user, "shelf")
	if err != nil {
		return err
	}
	if shelfHidden {
		rows = nil
	}
	answer.Albums = make([]album, len(rows))
	for i, row := range rows {
		answer.Albums[i] = album{row.ID, row.Title, artist{row.ArtistID, row.Artist}, row.Note}
	}
	row, err := q.PinsTrack(r.Ctx, user.ID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	songHidden, hideErr := r.conceals(user, "song")
	if hideErr != nil {
		return hideErr
	}
	if err == nil && !songHidden {
		answer.Track = &track{row.ID, row.Title, artist{row.ArtistID, row.Artist}, row.Note, row.Plays, row.FirstAt}
	}
	return r.JSON(http.StatusOK, answer)
}

type pinBody struct {
	ID   int64   `json:"id"`
	Note *string `json:"note"`
}

// setPins puts these in place of all pins the caller has.
func setPins(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Albums []pinBody `json:"albums"`
		Track  *pinBody  `json:"track"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected albums and track, each with an id")
	}
	if len(body.Albums) > maxPinnedAlbums {
		return r.Fail(CodeInvalidRequest, "at most %d albums can be pinned", maxPinnedAlbums)
	}
	pins := body.Albums
	if body.Track != nil {
		pins = append(slices.Clone(pins), *body.Track)
	}
	for _, pin := range pins {
		if pin.Note == nil {
			continue
		}
		note, ok := text.CleanBlock(*pin.Note, maxNote)
		if !ok {
			return r.Fail(CodeInvalidRequest, "a note is at most %d characters", maxNote)
		}
		*pin.Note = note
	}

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
	q := db.New(tx)
	// The user first, as in every write. It also keeps the corrections as they are.
	if err := q.LovesTouchUser(r.Ctx, caller.UserID); err != nil {
		return err
	}
	if body.Track != nil {
		id, err := corrections.Current(r.Ctx, q, caller.UserID, catalog.Tracks, body.Track.ID)
		if err != nil {
			return err
		}
		if id != nil {
			held, err := q.PinsHoldTrack(r.Ctx, *id)
			if err != nil {
				return err
			}
			if held == 0 {
				id = nil
			}
		}
		if id == nil {
			return r.Fail(CodeNotFound, "no such track")
		}
		body.Track.ID = *id
	}
	albums := make([]int64, len(body.Albums))
	for i, pin := range body.Albums {
		id, err := corrections.Current(r.Ctx, q, caller.UserID, catalog.Albums, pin.ID)
		if err != nil {
			return err
		}
		if id == nil {
			return r.Fail(CodeNotFound, "no such album")
		}
		if slices.Contains(albums[:i], *id) {
			return r.Fail(CodeInvalidRequest, "an album can be pinned once")
		}
		albums[i] = *id
	}
	held, err := q.PinsHoldAlbums(r.Ctx, albums)
	if err != nil {
		return err
	}
	if held != int64(len(albums)) {
		return r.Fail(CodeNotFound, "no such album")
	}

	if _, err := q.PinsClear(r.Ctx, caller.UserID); err != nil {
		return err
	}
	if body.Track != nil {
		if err := q.PinsAdd(r.Ctx, db.PinsAddParams{UserID: caller.UserID, TrackID: &body.Track.ID, Note: noteOf(*body.Track)}); err != nil {
			return err
		}
	}
	for i, pin := range body.Albums {
		if err := q.PinsAdd(r.Ctx, db.PinsAddParams{UserID: caller.UserID, Position: int16(i + 1), AlbumID: &albums[i], Note: noteOf(pin)}); err != nil {
			return err
		}
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func noteOf(pin pinBody) string {
	if pin.Note == nil {
		return ""
	}
	return *pin.Note
}
