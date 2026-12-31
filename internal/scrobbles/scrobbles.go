// Package scrobbles is the only writer of scrobbles, with corrections: every protocol goes through
// Submit and SetNowPlaying.
package scrobbles

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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

// prepared keeps its statements, and soon their plans, on the connection, as planning them takes longer than
// storing one play. The types of what they answer must not change, or each connection fails once after the
// migration.
type prepared struct{ db.DBTX }

func (p prepared) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return p.DBTX.Exec(ctx, sql, append([]any{pgx.QueryExecModeCacheStatement}, args...)...)
}

func (p prepared) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return p.DBTX.Query(ctx, sql, append([]any{pgx.QueryExecModeCacheStatement}, args...)...)
}

func (p prepared) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return p.DBTX.QueryRow(ctx, sql, append([]any{pgx.QueryExecModeCacheStatement}, args...)...)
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
	outcomes := make([]Outcome, len(items))
	var pending []catalog.Submission
	var indexes []int // of the pending ones in items
	now := time.Now().Unix()
	q := db.New(prepared{conn})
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
		pending = append(pending, item)
		indexes = append(indexes, i)
	}
	if len(pending) == 0 {
		return &outcomes, nil
	}
	if err := corrections.ApplyAll(ctx, q, userID, rules, pending); err != nil {
		return nil, err
	}
	resolved, err := resolve(ctx, q, pending)
	if err != nil {
		return nil, err
	}
	var artists []int64
	for _, ids := range resolved {
		artists = append(artists, ids.Artists[:]...)
	}

	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	q = db.New(prepared{tx})
	if locked, err := corrections.Lock(ctx, q, userID, rules, artists); err != nil || !locked {
		return nil, err
	}
	for start := 0; start < len(pending); {
		end := start + independent(pending[start:], resolved[start:])
		accepted, err := insert(ctx, q, userID, source, pending[start:end], resolved[start:end])
		if err != nil {
			return nil, err
		}
		for i, ok := range accepted {
			outcomes[indexes[start+i]] = OutcomeDuplicate
			if ok {
				outcomes[indexes[start+i]] = OutcomeAccepted
			}
		}
		start = end
	}
	return &outcomes, tx.Commit(ctx)
}

// resolve is catalog.Resolve for each of the items, with one query for all that the catalog has already.
func resolve(ctx context.Context, q *db.Queries, items []catalog.Submission) ([]catalog.Resolved, error) {
	artists, titles, albums, albumArtists := corrections.Columns(items)
	found, err := q.ScrobblesFind(ctx, db.ScrobblesFindParams{Artists: artists, Titles: titles, Albums: albums, AlbumArtists: albumArtists})
	if err != nil {
		return nil, err
	}
	type names struct{ artist, title, album, albumArtist string }
	created := map[names]catalog.Resolved{}
	resolved := make([]catalog.Resolved, len(items))
	for i, row := range found {
		item := items[i]
		ids := catalog.Resolved{TrackID: row.TrackID, Artists: [2]int64{row.ArtistID, row.OwnerID}}
		if item.Album != nil {
			ids.AlbumID = &found[i].AlbumID
		}
		if row.TrackID == 0 || item.Album != nil && row.AlbumID == 0 {
			name := names{artists[i], titles[i], albums[i], albumArtists[i]}
			known, ok := created[name]
			if !ok {
				if known, err = catalog.Resolve(ctx, q, catalog.Submission{Artist: item.Artist, Title: item.Title, Album: item.Album, AlbumArtist: item.AlbumArtist}); err != nil {
					return nil, err
				}
				created[name] = known
			}
			ids = known
		}
		if item.RecordingMbid != nil && !row.HasMbid {
			if err := q.CatalogSetTrackMbid(ctx, db.CatalogSetTrackMbidParams{ID: ids.TrackID, Mbid: *item.RecordingMbid}); err != nil {
				return nil, err
			}
		}
		resolved[i] = ids
	}
	return resolved, nil
}

// slackAfter is how many seconds later the same play may have begun.
func slackAfter(item catalog.Submission) int32 {
	if item.SlackAfterS != nil {
		return *item.SlackAfterS
	}
	return item.SlackS
}

// independent is how many plays from the first on can be stored by one query, which does not see its own
// plays: up to one that may be the same play as another before it.
func independent(items []catalog.Submission, ids []catalog.Resolved) int {
	starts := map[int64][]int64{}
	for i, item := range items {
		track := ids[i].TrackID
		if item.SlackS != 0 {
			for _, at := range starts[track] {
				if at >= item.ListenedAt-int64(item.SlackS) && at <= item.ListenedAt+int64(slackAfter(item)) {
					return i
				}
			}
		}
		starts[track] = append(starts[track], item.ListenedAt)
	}
	return len(items)
}

// insert says which of the plays were stored, as opposed to there already.
func insert(ctx context.Context, q *db.Queries, userID int64, source Source, items []catalog.Submission, ids []catalog.Resolved) ([]bool, error) {
	plays := db.ScrobblesInsertParams{
		UserID: userID, Source: string(source), TrackIds: make([]int64, len(items)), AlbumIds: make([]int64, len(items)), ListenedAt: make([]int64, len(items)),
		DurationMs: make([]int32, len(items)), PlayedMs: make([]int32, len(items)), Clients: make([]string, len(items)),
		SlackS: make([]int32, len(items)), SlackAfterS: make([]int32, len(items)),
	}
	for i, item := range items {
		plays.TrackIds[i], plays.ListenedAt[i] = ids[i].TrackID, item.ListenedAt
		plays.SlackS[i], plays.SlackAfterS[i] = item.SlackS, slackAfter(item)
		if ids[i].AlbumID != nil {
			plays.AlbumIds[i] = *ids[i].AlbumID
		}
		if item.DurationMs != nil {
			plays.DurationMs[i] = *item.DurationMs
		}
		if item.PlayedMs != nil {
			plays.PlayedMs[i] = *item.PlayedMs
		}
		if item.Client != nil {
			plays.Clients[i] = *item.Client
		}
	}
	rows, err := q.ScrobblesInsert(ctx, plays)
	if err != nil {
		return nil, err
	}
	stored := make(map[db.ScrobblesInsertRow]bool, len(rows))
	for _, row := range rows {
		stored[row] = true
	}
	accepted := make([]bool, len(items))
	for i := range items {
		play := db.ScrobblesInsertRow{TrackID: plays.TrackIds[i], ListenedAt: plays.ListenedAt[i]}
		accepted[i] = stored[play]
		// The same play again is a duplicate.
		delete(stored, play)
	}
	return accepted, nil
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
	q := db.New(prepared{conn})
	rules, err := corrections.Load(ctx, q, userID)
	if err != nil {
		return nil, err
	}
	corrected, err := corrections.Apply(ctx, q, userID, rules, item)
	if err != nil {
		return nil, err
	}
	resolved, err := resolve(ctx, q, []catalog.Submission{corrected})
	if err != nil {
		return nil, err
	}
	ids := resolved[0]
	stored, err := q.ScrobblesSetNowPlaying(ctx, db.ScrobblesSetNowPlayingParams{
		UserID: userID, Version: rules.Version, Artists: ids.Artists[:],
		TrackID: ids.TrackID, AlbumID: ids.AlbumID, Client: item.Client, LifetimeMs: lifetime,
	})
	if err != nil || stored != 1 {
		return nil, err
	}
	return &struct{}{}, nil
}

// ClearNowPlaying forgets it.
func ClearNowPlaying(ctx context.Context, a *app.App, userID int64) error {
	return a.Queries().ScrobblesClearNowPlaying(ctx, userID)
}
