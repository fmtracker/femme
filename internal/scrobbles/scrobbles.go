// Package scrobbles is the only writer of scrobbles, with corrections: every protocol goes through
// Submit and SetNowPlaying.
package scrobbles

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/text"
)

const (
	// 2002-10-01, before any scrobbling service existed.
	oldest        = 1_033_430_400
	futureSlack   = 600
	maxDurationMs = 86_400_000
)

// Source is where a play came from.
type Source string

// The sources.
const (
	SourceNative       Source = "native"
	SourceListenbrainz Source = "listenbrainz"
	SourceLastfm       Source = "lastfm"
	SourceImport       Source = "import"
	SourceConnection   Source = "connection"
)

// Outcome is what became of one submission.
type Outcome string

// The outcomes.
const (
	OutcomeAccepted  Outcome = "accepted"
	OutcomeDuplicate Outcome = "duplicate"
	OutcomeTooShort  Outcome = "too_short"
	OutcomeBadArtist Outcome = "bad_artist"
	OutcomeBadTrack  Outcome = "bad_track"
	OutcomeTooOld    Outcome = "too_old"
	OutcomeTooNew    Outcome = "too_new"
)

// The names SetNowPlaying refuses.
var (
	ErrBadArtist = errors.New("bad artist")
	ErrBadTrack  = errors.New("bad track")
)

// ValidDuration is a client's duration in milliseconds, or nil when it cannot be one.
func ValidDuration(value *int64) *int32 {
	if value == nil || *value < 1 || *value > maxDurationMs {
		return nil
	}
	ms := int32(*value) // in range: maxDurationMs fits
	return &ms
}

// ValidMbid is a client's MusicBrainz id, or nil when it cannot be one.
func ValidMbid(value *string) *string {
	if value == nil || len(*value) != 36 {
		return nil
	}
	for i := range len(*value) {
		switch c := (*value)[i]; i {
		case 8, 13, 18, 23:
			if c != '-' {
				return nil
			}
		default:
			if !compat.IsHex(c) {
				return nil
			}
		}
	}
	return value
}

func optionalText(value *string) *string {
	if value == nil {
		return nil
	}
	name, ok := text.Clean(*value)
	if !ok {
		return nil
	}
	return &name
}

func optionalDuration(value *int32) *int32 {
	if value == nil || *value < 1 || *value > maxDurationMs {
		return nil
	}
	return value
}

// clean returns the item with names trimmed and unusable optional values removed, or why it names
// nothing.
func clean(item catalog.Submission) (catalog.Submission, Outcome) {
	var ok bool
	if item.Artist, ok = text.Clean(item.Artist); !ok {
		return item, OutcomeBadArtist
	}
	if item.Title, ok = text.Clean(item.Title); !ok {
		return item, OutcomeBadTrack
	}
	item.Album = optionalText(item.Album)
	item.AlbumArtist = optionalText(item.AlbumArtist)
	item.Client = optionalText(item.Client)
	item.RecordingMbid = ValidMbid(item.RecordingMbid)
	item.DurationMs = optionalDuration(item.DurationMs)
	item.PlayedMs = optionalDuration(item.PlayedMs)
	return item, ""
}

// playedEnough is half the track or four minutes, and longer than 30 seconds. Doubled to avoid
// rounding.
func playedEnough(durationMs, playedMs int32) bool {
	return durationMs > 30_000 && int64(playedMs)*2 >= int64(min(durationMs, 2*240_000))
}

// check returns why a cleaned item does not count, or nothing.
func check(item catalog.Submission, now int64) Outcome {
	switch {
	case item.ListenedAt < oldest:
		return OutcomeTooOld
	case item.ListenedAt > now+futureSlack:
		return OutcomeTooNew
	case item.Rule == catalog.RuleDefault && item.DurationMs != nil && item.PlayedMs != nil && !playedEnough(*item.DurationMs, *item.PlayedMs):
		return OutcomeTooShort
	}
	return ""
}

// Rejection says why Submit would ignore this item, for protocols that reject a whole request
// instead. Empty when it would not.
func Rejection(item catalog.Submission) Outcome {
	item, reason := clean(item)
	if reason != "" {
		return reason
	}
	return check(item, time.Now().Unix())
}

// Submit stores the plays of one batch in a single transaction and says what became of each, in
// order.
func Submit(ctx context.Context, a *app.App, userID int64, source Source, items []catalog.Submission) ([]Outcome, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Release()
	return corrections.Retry(ctx, conn, userID, func() (*[]Outcome, error) { return submitOnce(ctx, conn, userID, source, items) })
}

// submitOnce returns nil when the user's corrections changed meanwhile and nothing was stored.
func submitOnce(ctx context.Context, conn *pgxpool.Conn, userID int64, source Source, items []catalog.Submission) (*[]Outcome, error) {
	type play struct {
		index int
		item  catalog.Submission
		ids   catalog.Resolved
	}
	outcomes := make([]Outcome, len(items))
	var pending []play
	var artists []int64
	now := time.Now().Unix()
	q := db.New(conn)
	rules, err := corrections.Load(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	for i, raw := range items {
		item, reason := clean(raw)
		if reason == "" {
			reason = check(item, now)
		}
		if reason != "" {
			outcomes[i] = reason
			continue
		}
		if item, err = corrections.Apply(ctx, q, userID, rules, item); err != nil {
			return nil, err
		}
		ids, err := catalog.Resolve(ctx, q, item)
		if err != nil {
			return nil, err
		}
		pending = append(pending, play{i, item, ids})
		artists = append(artists, ids.Artists[:]...)
	}
	if len(pending) == 0 {
		return &outcomes, nil
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	q = db.New(tx)
	if locked, err := corrections.Lock(ctx, q, userID, rules, artists); err != nil || !locked {
		return nil, err
	}
	for _, play := range pending {
		slackAfter := play.item.SlackS
		if play.item.SlackAfterS != nil {
			slackAfter = *play.item.SlackAfterS
		}
		inserted, err := q.ScrobblesInsert(ctx, db.ScrobblesInsertParams{
			UserID: userID, TrackID: play.ids.TrackID, AlbumID: play.ids.AlbumID, ListenedAt: play.item.ListenedAt,
			DurationMs: play.item.DurationMs, PlayedMs: play.item.PlayedMs, Client: play.item.Client, Source: string(source),
			SlackS: play.item.SlackS, SlackAfterS: slackAfter,
		})
		if err != nil {
			return nil, err
		}
		outcomes[play.index] = OutcomeDuplicate
		if inserted == 1 {
			outcomes[play.index] = OutcomeAccepted
		}
	}
	return &outcomes, tx.Commit(ctx)
}

// Changes are new names for one play; nil keeps what it has. An empty album takes the play off its
// album.
type Changes struct {
	Artist      *string
	Title       *string
	Album       *string
	AlbumArtist *string
}

// EditOutcome is what became of an edit.
type EditOutcome string

// The outcomes of an edit.
const (
	EditEdited    EditOutcome = "edited"
	EditNoPlay    EditOutcome = "no_play"
	EditBadName   EditOutcome = "bad_name"
	EditDuplicate EditOutcome = "duplicate"
)

// Edit moves one play to other names, corrected like any play's. The player sending it again would
// store it again.
func Edit(ctx context.Context, a *app.App, userID, id int64, changes Changes) (EditOutcome, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	return corrections.Retry(ctx, conn, userID, func() (*EditOutcome, error) {
		outcome, err := editOnce(ctx, conn, userID, id, changes)
		if outcome == "" {
			return nil, err
		}
		return &outcome, err
	})
}

// editOnce returns nothing when the user's corrections changed meanwhile and nothing was stored.
func editOnce(ctx context.Context, conn *pgxpool.Conn, userID, id int64, changes Changes) (EditOutcome, error) {
	q := db.New(conn)
	rules, err := corrections.Load(ctx, q, userID)
	if err != nil {
		return "", err
	}
	old, err := q.ScrobblesNames(ctx, db.ScrobblesNamesParams{ID: id, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return EditNoPlay, nil
	}
	if err != nil {
		return "", err
	}
	item, ok := changes.apply(old)
	if !ok {
		return EditBadName, nil
	}
	if item, err = corrections.Apply(ctx, q, userID, rules, item); err != nil {
		return "", err
	}
	ids, err := catalog.Resolve(ctx, q, item)
	if err != nil {
		return "", err
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	q = db.New(tx)
	if locked, err := corrections.Lock(ctx, q, userID, rules, ids.Artists[:]); err != nil || !locked {
		return "", err
	}
	taken, err := q.ScrobblesTaken(ctx, db.ScrobblesTakenParams{ID: id, UserID: userID, TrackID: ids.TrackID})
	if err != nil {
		return "", err
	}
	if taken > 0 {
		return EditDuplicate, nil
	}
	edited, err := q.ScrobblesRename(ctx, db.ScrobblesRenameParams{ID: id, UserID: userID, TrackID: ids.TrackID, AlbumID: ids.AlbumID})
	if err != nil {
		return "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", err
	}
	if edited != 1 {
		return EditNoPlay, nil
	}
	return EditEdited, nil
}

// apply returns the play under its new names, or false when one of them cannot be one.
func (c Changes) apply(old db.ScrobblesNamesRow) (catalog.Submission, bool) {
	artist, title, album, albumArtist := old.Artist, old.Title, old.Album, old.AlbumArtist
	if c.Artist != nil {
		artist = *c.Artist
	}
	if c.Title != nil {
		title = *c.Title
	}
	if c.Album != nil {
		// A new album is by the artist unless told otherwise.
		album, albumArtist = c.Album, nil
	}
	if c.AlbumArtist != nil {
		albumArtist = c.AlbumArtist
	}
	if album != nil && *album == "" {
		album = nil
	}
	item, reason := clean(catalog.Submission{Artist: artist, Title: title, Album: album, AlbumArtist: albumArtist})
	return item, reason == "" && (item.Album != nil) == (album != nil) && (item.AlbumArtist != nil) == (albumArtist != nil)
}

// Filter says which of a user's plays to delete: those that match every field set. To is exclusive.
type Filter struct {
	IDs    *[]int64
	Artist *int64
	Album  *int64
	Track  *int64
	From   *int64
	To     *int64
	Source *Source
}

// Delete deletes them and says how many there were.
func Delete(ctx context.Context, a *app.App, userID int64, filter Filter) (int64, error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := db.New(tx)
	if err := q.ScrobblesTouchUser(ctx, userID); err != nil {
		return 0, err
	}
	match := db.ScrobblesDeleteParams{
		UserID: userID, Album: filter.Album, Track: filter.Track, Since: filter.From, Until: filter.To, Source: (*string)(filter.Source),
	}
	if filter.IDs != nil {
		// Never null, which would match every play.
		match.Ids = append([]int64{}, *filter.IDs...)
	}
	if filter.Artist != nil {
		artist, err := catalog.FollowArtist(ctx, q, *filter.Artist)
		if err != nil {
			return 0, err
		}
		match.Artist = &artist
	}
	deleted, err := q.ScrobblesDelete(ctx, match)
	if err != nil || deleted == 0 {
		return 0, err
	}
	return deleted, tx.Commit(ctx)
}

// SetNowPlaying replaces what the user is playing; it lapses after the track's length (10 minutes if
// unknown, 6 hours at most).
func SetNowPlaying(ctx context.Context, a *app.App, userID int64, item catalog.Submission) error {
	item, reason := clean(item)
	switch reason {
	case OutcomeBadArtist:
		return ErrBadArtist
	case OutcomeBadTrack:
		return ErrBadTrack
	}
	conn, err := a.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	_, err = corrections.Retry(ctx, conn, userID, func() (*struct{}, error) { return playOnce(ctx, conn, userID, item) })
	return err
}

// playOnce returns nil when the user's corrections changed meanwhile and nothing was stored.
func playOnce(ctx context.Context, conn *pgxpool.Conn, userID int64, item catalog.Submission) (*struct{}, error) {
	lifetime := int32(10 * 60_000)
	if item.DurationMs != nil {
		lifetime = min(*item.DurationMs, 6*3_600_000)
	}
	q := db.New(conn)
	rules, err := corrections.Load(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	corrected, err := corrections.Apply(ctx, q, userID, rules, item)
	if err != nil {
		return nil, err
	}
	ids, err := catalog.Resolve(ctx, q, corrected)
	if err != nil {
		return nil, err
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	q = db.New(tx)
	if n, err := q.ScrobblesHoldUser(ctx, db.ScrobblesHoldUserParams{UserID: userID, Version: rules.Version}); err != nil || n != 1 {
		return nil, err
	}
	if held, err := corrections.HoldArtists(ctx, q, ids.Artists[:]); err != nil || !held {
		return nil, err
	}
	if err := q.ScrobblesSetNowPlaying(ctx, db.ScrobblesSetNowPlayingParams{
		UserID: userID, TrackID: ids.TrackID, AlbumID: ids.AlbumID, Client: item.Client, LifetimeMs: lifetime,
	}); err != nil {
		return nil, err
	}
	return &struct{}{}, tx.Commit(ctx)
}

// ClearNowPlaying forgets it.
func ClearNowPlaying(ctx context.Context, a *app.App, userID int64) error {
	return a.Queries().ScrobblesClearNowPlaying(ctx, userID)
}
