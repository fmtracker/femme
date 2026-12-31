package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/art"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/covers"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/objects"
)

type fetches = art.Fetches

// artRoutes serve cover art, then a placeholder: a known album, artist or track always has an image. Covers
// users supplied for their own plays and profiles come from where objects keeps them.
func (s *Server) artRoutes(router gin.IRoutes) {
	router.GET("/v1/art/albums/:id", s.handle(albumArt))
	router.GET("/v1/art/artists/:id", s.handle(artistArt))
	router.GET("/v1/art/tracks/:id", s.handle(trackArt))
	router.GET("/v1/art/covers/:key", s.handle(func(r *Request) error { return userImage(r, objects.Covers) }))
	router.GET("/v1/art/profiles/:key", s.handle(func(r *Request) error { return userImage(r, objects.ProfileImages) }))
	router.PUT("/v1/me/covers/:track", s.handle(setCover))
	router.DELETE("/v1/me/covers/:track", s.handle(removeCover))
}

var errNotAnImage = errors.New("NotAnImage")

func (r *Request) sendImage(image *art.Image) {
	r.SetHeader("X-Content-Type-Options", "nosniff")
	if image == nil {
		// Short, so real art shows up soon after a source recovers.
		r.sendPlaceholder("public, max-age=300")
		return
	}
	r.SetHeader("X-Art-Source", image.Source)
	r.SetHeader("Cache-Control", "public, max-age=86400")
	r.Bytes(http.StatusOK, image.ContentType, image.Body)
}

// sendStored sends an image of our own.
func (r *Request) sendStored(source string, body []byte) error {
	contentType := objects.ImageType(body)
	if contentType == "" {
		return errNotAnImage
	}
	r.sendImage(&art.Image{Source: source, ContentType: contentType, Body: body})
	return nil
}

func (r *Request) sendPlaceholder(cacheControl string) {
	r.SetHeader("X-Art-Source", "placeholder")
	r.SetHeader("Cache-Control", cacheControl)
	r.Bytes(http.StatusOK, "image/svg+xml", art.Placeholder)
}

// sendFetched asks upstream when there is a place for that. Without one it answers with a placeholder
// nobody keeps, since the image may well exist.
func (r *Request) sendFetched(fetch func() *art.Image) {
	address := r.ClientIP()
	if !r.fetches.Take(address) {
		r.SetHeader("X-Content-Type-Options", "nosniff")
		r.sendPlaceholder("no-store")
		return
	}
	defer r.fetches.Give(address)
	r.sendImage(fetch())
}

// artSize reads the size parameter. It answers the request itself when that is no size, and returns "".
func (r *Request) artSize() (art.Size, error) {
	query, err := r.Query()
	if err != nil {
		return "", err
	}
	name, ok := query.Get("size")
	if !ok {
		return art.Medium, nil
	}
	size := art.Size(name)
	if size.Pixels() == "" {
		return "", r.Fail(CodeInvalidRequest, "size is small, medium or large")
	}
	return size, nil
}

// sendChosen answers with the picture an admin gave the item, if there is one.
func (r *Request) sendChosen(q *db.Queries, kind catalog.Kind, id int64) (bool, error) {
	image, err := q.ArtPicture(r.Ctx, db.ArtPictureParams{Kind: string(kind), ItemID: id})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, r.sendStored("admin", image)
}

func albumArt(r *Request) error {
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such album")
	}
	size, err := r.artSize()
	if size == "" {
		return err
	}
	return r.sendAlbumArt(r.App.Lookups(), id, size)
}

func (r *Request) sendAlbumArt(q *db.Queries, id int64, size art.Size) error {
	if sent, err := r.sendChosen(q, catalog.Albums, id); err != nil || sent {
		return err
	}
	album, err := q.ArtAlbum(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such album")
	}
	if err != nil {
		return err
	}
	r.sendFetched(func() *art.Image { return r.finder.Album(r.Ctx, album, size) })
	return nil
}

func artistArt(r *Request) error {
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such artist")
	}
	size, err := r.artSize()
	if size == "" {
		return err
	}
	return r.sendArtistArt(r.App.Lookups(), id, size)
}

func (r *Request) sendArtistArt(q *db.Queries, id int64, size art.Size) error {
	followed, err := catalog.FollowArtist(r.Ctx, q, id)
	if err != nil {
		return err
	}
	if sent, err := r.sendChosen(q, catalog.Artists, followed); err != nil || sent {
		return err
	}
	artist, err := q.ArtArtist(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such artist")
	}
	if err != nil {
		return err
	}
	r.sendFetched(func() *art.Image { return r.finder.Artist(r.Ctx, artist, size) })
	return nil
}

// trackArt is the cover of the album the track was played from most, or else the picture of its artist.
func trackArt(r *Request) error {
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such track")
	}
	size, err := r.artSize()
	if size == "" {
		return err
	}
	track, err := r.App.Queries().ArtTrack(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such track")
	}
	if err != nil {
		return err
	}
	q := r.App.Lookups()
	if track.AlbumID != nil {
		return r.sendAlbumArt(q, *track.AlbumID, size)
	}
	return r.sendArtistArt(q, track.ArtistID, size)
}

// userImage may be seen by whoever has the address: pages load images without a token.
func userImage(r *Request, table objects.Table) error {
	key := r.Param("key")
	if _, ok := auth.ParseSecret(key); !ok {
		return r.Fail(CodeNotFound, "no such image")
	}
	stored, err := storedImage(r.Ctx, r.App.Lookups(), table, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such image")
	}
	if err != nil {
		return err
	}
	image, err := objects.Load(r.Ctx, r.App, table, stored.Key, stored.Image)
	if err != nil {
		if !objects.IsOutage(err) {
			return err
		}
		return r.Fail(CodeInternal, "this image cannot be read right now")
	}
	return r.sendStored("user", image)
}

func storedImage(ctx context.Context, q *db.Queries, table objects.Table, key string) (db.ArtCoverRow, error) {
	if table == objects.Covers {
		return q.ArtCover(ctx, key)
	}
	row, err := q.ArtProfileImage(ctx, key)
	return db.ArtCoverRow(row), err
}

// setCover takes the image itself as the body.
func setCover(r *Request) error {
	caller, err := r.Require(auth.AccessScrobble)
	if caller == nil {
		return err
	}
	trackID, ok := r.ID("track")
	if !ok {
		return r.Fail(CodeNotFound, "no such track")
	}
	outcome, err := covers.Set(r.Ctx, r.App, caller.UserID, trackID, r.Body())
	if err != nil {
		return err
	}
	switch outcome {
	case covers.OutcomeNoTrack:
		return r.Fail(CodeNotFound, "no such track")
	case covers.OutcomeNotImage:
		return r.Fail(CodeInvalidRequest, "send a JPEG, PNG or WebP image")
	case covers.OutcomeTooLarge:
		return r.Fail(CodeInvalidRequest, "a cover is at most 1 MB")
	case covers.OutcomeTurnedOff:
		return r.TurnedOff("new pictures")
	case covers.OutcomeFull:
		return r.Fail(CodeInvalidRequest, "your covers use all of their %d MB, remove some first", r.App.Values().CoversBytes/(1024*1024))
	case covers.OutcomeUnavailable:
		return r.Fail(CodeInternal, "images cannot be stored right now, try again later")
	case covers.OutcomeTooMany:
		return r.Fail(CodeRateLimited, "at most %d new covers an hour, try again later", r.App.Values().CoversPerHour)
	}
	r.Status(http.StatusNoContent)
	return nil
}

func removeCover(r *Request) error {
	caller, err := r.Require(auth.AccessScrobble)
	if caller == nil {
		return err
	}
	trackID, ok := r.ID("track")
	if !ok {
		return r.Fail(CodeNotFound, "no such track")
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	current, err := corrections.Current(r.Ctx, q, caller.UserID, catalog.Tracks, trackID)
	if err != nil {
		return err
	}
	if current == nil {
		current = &trackID
	}
	if err := q.ArtRemoveCover(r.Ctx, db.ArtRemoveCoverParams{UserID: caller.UserID, TrackID: *current}); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}
