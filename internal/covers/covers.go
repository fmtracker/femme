// Package covers is the only writer of covers: images a user supplied for their own plays of a
// track, for music no art source knows. They never replace what other users see.
package covers

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/settings"
	"github.com/fmtracker/femme/internal/text"
)

// MaxImage is the largest cover in bytes.
const MaxImage = 1024 * 1024

// Outcome is what became of a cover.
type Outcome string

// The outcomes.
const (
	OutcomeStored      Outcome = "stored"
	OutcomeNoTrack     Outcome = "no_track"
	OutcomeNotImage    Outcome = "not_image"
	OutcomeTooLarge    Outcome = "too_large"
	OutcomeFull        Outcome = "full"
	OutcomeTooMany     Outcome = "too_many"
	OutcomeUnavailable Outcome = "unavailable"
	OutcomeTurnedOff   Outcome = "turned_off"
)

// Set sets the user's cover for a track, or for what the user's corrections make of it. The same
// image again keeps its address.
func Set(ctx context.Context, a *app.App, userID, sentID int64, image []byte) (Outcome, error) {
	if len(image) > MaxImage {
		return OutcomeTooLarge, nil
	}
	if objects.ImageType(image) == "" {
		return OutcomeNotImage, nil
	}
	values := a.Values()
	if !values.Pictures {
		return OutcomeTurnedOff, nil
	}
	key, digest := auth.NewKey(), objects.DigestOf(image)

	// No connection is held while waiting for a slot, or for the bucket.
	a.CoverSlots.Wait()
	defer a.CoverSlots.Post()
	if outcome, err := admit(ctx, a, values, userID, sentID, image, digest[:]); err != nil || outcome != "" {
		return outcome, err
	}
	inRow, err := objects.Store(ctx, a, objects.Covers, key, image)
	if err != nil {
		if objects.IsOutage(err) {
			return OutcomeUnavailable, nil
		}
		return "", err
	}

	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := q.CoversHoldUser(ctx, userID); err != nil {
		return "", err
	}
	// Again, now that nothing can change it. What was stored for nothing, the worker deletes.
	trackID, err := corrections.Current(ctx, q, userID, catalog.Tracks, sentID)
	if err != nil {
		return "", err
	}
	if trackID == nil {
		return OutcomeNoTrack, nil
	}
	if outcome, err := settled(ctx, q, userID, *trackID, image, digest[:], values.CoversBytes); err != nil || outcome != "" {
		return outcome, err
	}
	if err := q.CoversStore(ctx, db.CoversStoreParams{
		UserID: userID, TrackID: *trackID, Key: key, Image: inRow, Size: int32(len(image)), Digest: digest[:], // at most 1 MB
	}); err != nil {
		return "", err
	}
	if inRow == nil {
		if err := objects.Claim(ctx, q, objects.Covers, key); err != nil {
			return "", err
		}
	}
	return OutcomeStored, tx.Commit(ctx)
}

// admit returns the outcome when the image need not or may not be stored, and nothing otherwise.
func admit(ctx context.Context, a *app.App, values settings.Values, userID, sentID int64, image, digest []byte) (Outcome, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	q := db.New(conn)
	trackID, err := corrections.Current(ctx, q, userID, catalog.Tracks, sentID)
	if err != nil {
		return "", err
	}
	if trackID == nil {
		return OutcomeNoTrack, nil
	}
	if outcome, err := settled(ctx, q, userID, *trackID, image, digest, values.CoversBytes); err != nil || outcome != "" {
		return outcome, err
	}
	count, err := auth.Hit(ctx, q, "cover:"+strconv.FormatInt(userID, 10), 60*60)
	if err != nil {
		return "", err
	}
	if int64(count) > int64(values.CoversPerHour) {
		return OutcomeTooMany, nil
	}
	return "", nil
}

// settled returns the outcome when there is nothing to store: players send the same image with every
// play.
func settled(ctx context.Context, q *db.Queries, userID, trackID int64, image, digest []byte, most uint32) (Outcome, error) {
	state, err := q.CoversState(ctx, db.CoversStateParams{UserID: userID, TrackID: trackID, Digest: digest})
	switch {
	case err != nil:
		return "", err
	case state.Same:
		return OutcomeStored, nil
	case state.Used+int64(len(image)) > int64(most):
		return OutcomeFull, nil
	}
	return "", nil
}

// SetEncoded sets the cover a play came with. In an import the cover may come before its play.
func SetEncoded(ctx context.Context, a *app.App, userID int64, artist, title, encoded string) (Outcome, error) {
	if len(encoded)%4 != 0 {
		return OutcomeNotImage, nil
	}
	if len(encoded)/4*3-strings.Count(encoded[max(0, len(encoded)-2):], "=") > MaxImage {
		return OutcomeTooLarge, nil
	}
	image, err := base64.StdEncoding.Strict().DecodeString(encoded)
	// The decoder would skip line breaks.
	if err != nil || strings.ContainsAny(encoded, "\r\n") {
		return OutcomeNotImage, nil
	}
	trackID, err := findTrack(ctx, a, userID, artist, title)
	if err != nil {
		return "", err
	}
	if trackID == nil {
		return OutcomeNoTrack, nil
	}
	return Set(ctx, a, userID, *trackID, image)
}

// findTrack finds or creates the track under the user's rules, or gives nil when the names name none.
func findTrack(ctx context.Context, a *app.App, userID int64, artist, title string) (*int64, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	q := db.New(conn)
	rules, err := corrections.Load(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	var item catalog.Submission
	var hasArtist, hasTitle bool
	item.Artist, hasArtist = text.Clean(artist)
	item.Title, hasTitle = text.Clean(title)
	if !hasArtist || !hasTitle {
		return nil, nil
	}
	if item, err = corrections.Apply(ctx, q, userID, rules, item); err != nil {
		return nil, err
	}
	id, err := catalog.ResolveItem(ctx, q, catalog.Tracks, item.Artist, item.Title)
	return &id, err
}
