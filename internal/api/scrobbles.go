package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/covers"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
)

func (s *Server) scrobbleRoutes(router gin.IRoutes) {
	router.POST("/v1/scrobbles", s.handle(submitScrobbles))
	router.DELETE("/v1/scrobbles", s.handle(deleteScrobbles))
	router.PATCH("/v1/scrobbles/:id", s.handle(editScrobble))
	router.DELETE("/v1/scrobbles/:id", s.handle(deleteScrobble))
	router.PUT("/v1/now-playing", s.handle(setNowPlaying))
	router.DELETE("/v1/now-playing", s.handle(clearNowPlaying))
	router.GET("/v1/users/:username/scrobbles", s.handle(history))
}

// sentPlay is a play as sent by a client. The scrobble rule is ours to choose, so it is not a field
// here.
type sentPlay struct {
	Artist        string  `json:"artist"`
	Title         string  `json:"title"`
	Album         *string `json:"album"`
	AlbumArtist   *string `json:"album_artist"`
	RecordingMbid *string `json:"recording_mbid"`
	ListenedAt    int64   `json:"listened_at"`
	DurationMs    *int64  `json:"duration_ms"`
	PlayedMs      *int64  `json:"played_ms"`
	Client        *string `json:"client"`
	// Cover is a base64 image for the user's own plays of this track.
	Cover *string `json:"cover"`
}

func (p sentPlay) submission() catalog.Submission {
	return catalog.Submission{
		Artist: p.Artist, Title: p.Title, Album: p.Album, AlbumArtist: p.AlbumArtist, RecordingMbid: p.RecordingMbid,
		ListenedAt: p.ListenedAt, DurationMs: scrobbles.ValidDuration(p.DurationMs), PlayedMs: scrobbles.ValidDuration(p.PlayedMs),
		Client: p.Client,
	}
}

// Each cover costs several queries and a transaction of its own.
const maxCovers = 50

func submitScrobbles(r *Request) error {
	caller, err := r.Require(auth.AccessScrobble)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Scrobbles []sentPlay `json:"scrobbles"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, `expected {"scrobbles":[...]}, each with artist, title and listened_at`)
	}
	if len(body.Scrobbles) == 0 || len(body.Scrobbles) > 1000 {
		return r.Fail(CodeInvalidRequest, "send 1 to 1000 scrobbles")
	}

	items := make([]catalog.Submission, len(body.Scrobbles))
	for i, play := range body.Scrobbles {
		items[i] = play.submission()
	}
	results, err := scrobbles.Submit(r.Ctx, r.App, caller.UserID, scrobbles.SourceNative, items)
	if err != nil {
		return err
	}

	var answer struct {
		Accepted   int                 `json:"accepted"`
		Duplicates int                 `json:"duplicates"`
		Ignored    int                 `json:"ignored"`
		Results    []scrobbles.Outcome `json:"results"`
		// CoversRefused is apart: a bad cover never costs the play it came with.
		CoversRefused int `json:"covers_refused"`
	}
	answer.Results = results
	for _, result := range results {
		switch result {
		case scrobbles.OutcomeAccepted:
			answer.Accepted++
		case scrobbles.OutcomeDuplicate:
			answer.Duplicates++
		default:
			answer.Ignored++
		}
	}
	sent := 0
	for i, play := range body.Scrobbles {
		if play.Cover == nil {
			continue
		}
		sent++
		var outcome covers.Outcome
		if sent <= maxCovers && (results[i] == scrobbles.OutcomeAccepted || results[i] == scrobbles.OutcomeDuplicate) {
			if outcome, err = covers.SetEncoded(r.Ctx, r.App, caller.UserID, play.Artist, play.Title, *play.Cover); err != nil {
				return err
			}
		}
		if outcome != covers.OutcomeStored {
			answer.CoversRefused++
		}
	}
	return r.JSON(http.StatusOK, answer)
}

func setNowPlaying(r *Request) error {
	caller, err := r.Require(auth.AccessScrobble)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Artist        string  `json:"artist"`
		Title         string  `json:"title"`
		Album         *string `json:"album"`
		AlbumArtist   *string `json:"album_artist"`
		RecordingMbid *string `json:"recording_mbid"`
		DurationMs    *int64  `json:"duration_ms"`
		Client        *string `json:"client"`
		Cover         *string `json:"cover"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected artist and title")
	}
	err = scrobbles.SetNowPlaying(r.Ctx, r.App, caller.UserID, catalog.Submission{
		Artist: body.Artist, Title: body.Title, Album: body.Album, AlbumArtist: body.AlbumArtist, RecordingMbid: body.RecordingMbid,
		DurationMs: scrobbles.ValidDuration(body.DurationMs), Client: body.Client,
	})
	if errors.Is(err, scrobbles.ErrBadArtist) || errors.Is(err, scrobbles.ErrBadTrack) {
		return r.Fail(CodeInvalidRequest, "artist and title must be 1 to 800 bytes of text")
	}
	if err != nil {
		return err
	}
	if body.Cover != nil {
		if _, err := covers.SetEncoded(r.Ctx, r.App, caller.UserID, body.Artist, body.Title, *body.Cover); err != nil {
			return err
		}
	}
	r.Status(http.StatusNoContent)
	return nil
}

func clearNowPlaying(r *Request) error {
	caller, err := r.Require(auth.AccessScrobble)
	if err != nil || caller == nil {
		return err
	}
	if err := scrobbles.ClearNowPlaying(r.Ctx, r.App, caller.UserID); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func deleteScrobble(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such scrobble")
	}
	deleted, err := scrobbles.Delete(r.Ctx, r.App, caller.UserID, scrobbles.Filter{IDs: &[]int64{id}})
	if err != nil {
		return err
	}
	if deleted != 1 {
		return r.Fail(CodeNotFound, "no such scrobble")
	}
	r.Status(http.StatusNoContent)
	return nil
}

const badFilter = "expected at least one of ids, artist, album, track, from, to and source, each once, and nothing else"

// The fields of a filter, each of which can be given once.
const filterFields = 7

func deleteScrobbles(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	// Anything odd is refused: a filter with a typo must not delete more than was meant. Parameters
	// past the limit of the query are dropped without a word, so they are counted first.
	if strings.Count(r.RawQuery(), "&") >= filterFields {
		return r.Fail(CodeInvalidRequest, badFilter)
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	var filter scrobbles.Filter
	given := map[string]bool{}
	for _, parameter := range query {
		set, known := filterSetters[parameter.Name]
		if !known || given[parameter.Name] {
			return r.Fail(CodeInvalidRequest, badFilter)
		}
		given[parameter.Name] = true
		// ParseInt would read 2_26 as 226.
		if strings.Contains(parameter.Value, "_") || !set(&filter, parameter.Value) {
			return r.Fail(CodeInvalidRequest, "ids is a list of up to 1000 numbers; artist, album, track, from and to are numbers; source is native, listenbrainz, lastfm, import or connection")
		}
	}
	if len(given) == 0 {
		return r.Fail(CodeInvalidRequest, badFilter)
	}
	deleted, err := scrobbles.Delete(r.Ctx, r.App, caller.UserID, filter)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		Deleted int64 `json:"deleted"`
	}{deleted})
}

var filterSetters = map[string]func(*scrobbles.Filter, string) bool{
	"ids":    func(f *scrobbles.Filter, value string) bool { return setIDs(&f.IDs, value) },
	"artist": func(f *scrobbles.Filter, value string) bool { return setID(&f.Artist, value) },
	"album":  func(f *scrobbles.Filter, value string) bool { return setID(&f.Album, value) },
	"track":  func(f *scrobbles.Filter, value string) bool { return setID(&f.Track, value) },
	"from":   func(f *scrobbles.Filter, value string) (ok bool) { f.From, ok = timeParam(&value); return ok },
	"to":     func(f *scrobbles.Filter, value string) (ok bool) { f.To, ok = timeParam(&value); return ok },
	"source": func(f *scrobbles.Filter, value string) bool {
		source := scrobbles.Source(value)
		f.Source = &source
		switch source {
		case scrobbles.SourceNative, scrobbles.SourceListenbrainz, scrobbles.SourceLastfm, scrobbles.SourceImport, scrobbles.SourceConnection:
			return true
		}
		return false
	},
}

func setID(field **int64, value string) bool {
	id, ok := compat.ParseInt(value, 64)
	*field = &id
	return ok
}

func setIDs(field **[]int64, value string) bool {
	var ids []int64
	for part := range strings.SplitSeq(value, ",") {
		id, ok := compat.ParseInt(part, 64)
		if !ok {
			return false
		}
		ids = append(ids, id)
	}
	*field = &ids
	return len(ids) <= 1000
}

func editScrobble(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such scrobble")
	}
	var body struct {
		Artist      *string `json:"artist"`
		Title       *string `json:"title"`
		Album       *string `json:"album"`
		AlbumArtist *string `json:"album_artist"`
	}
	if !r.Parse(&body) || body.Artist == nil && body.Title == nil && body.Album == nil && body.AlbumArtist == nil {
		return r.Fail(CodeInvalidRequest, "expected artist, title, album or album_artist")
	}
	outcome, err := scrobbles.Edit(r.Ctx, r.App, caller.UserID, id, scrobbles.Changes(body))
	if err != nil {
		return err
	}
	switch outcome {
	case scrobbles.EditNoPlay:
		return r.Fail(CodeNotFound, "no such scrobble")
	case scrobbles.EditBadName:
		return r.Fail(CodeInvalidRequest, "names are 1 to 800 bytes of text")
	case scrobbles.EditDuplicate:
		return r.Fail(CodeConflict, "that play exists already")
	}
	r.Status(http.StatusNoContent)
	return nil
}

// cursor is where a page of history or loves ends: `<time in microseconds>_<id>`.
type cursor struct {
	at *time.Time
	id *int64
}

// cursorParam reads an optional cursor.
func cursorParam(value *string) (cursor, bool) {
	if value == nil {
		return cursor{}, true
	}
	before, after, ok := strings.Cut(*value, "_")
	if !ok {
		return cursor{}, false
	}
	micros, ok := compat.ParseInt(before, 64)
	if most := int64(maxUnix * 1_000_000); !ok || micros < -most || micros > most {
		return cursor{}, false
	}
	id, ok := compat.ParseInt(after, 64)
	at := time.UnixMicro(micros).UTC()
	return cursor{at: &at, id: &id}, ok
}

func cursorAt(at time.Time, id int64) *string {
	text := fmt.Sprintf("%d_%d", at.UnixMicro(), id)
	return &text
}

func history(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
	}
	from, ok := timeParam(query.Ptr("from"))
	if !ok {
		return r.Fail(CodeInvalidRequest, "from is a Unix time in seconds")
	}
	to, ok := timeParam(query.Ptr("to"))
	if !ok {
		return r.Fail(CodeInvalidRequest, "to is a Unix time in seconds")
	}
	before, ok := cursorParam(query.Ptr("before"))
	if !ok {
		return r.Fail(CodeInvalidRequest, "invalid cursor")
	}

	// One extra row tells whether another page exists.
	rows, err := r.App.Queries().ApiScrobblesHistory(r.Ctx, db.ApiScrobblesHistoryParams{
		UserID: user.ID, Since: from, Until: to, Before: before.at, BeforeID: before.id, Most: limit + 1,
	})
	if err != nil {
		return err
	}

	type artist struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	type track struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
		Loved bool   `json:"loved"`
	}
	type album struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	}
	type entry struct {
		ID         int64   `json:"id"`
		ListenedAt int64   `json:"listened_at"`
		Artist     artist  `json:"artist"`
		Track      track   `json:"track"`
		Album      *album  `json:"album"`
		Client     *string `json:"client"`
		Source     string  `json:"source"`
		Cover      *string `json:"cover"`
	}
	var answer struct {
		Scrobbles []entry `json:"scrobbles"`
		Next      *string `json:"next"`
	}
	if int64(len(rows)) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		answer.Next = cursorAt(last.ListenedAt, last.ID)
	}
	answer.Scrobbles = make([]entry, len(rows))
	for i, row := range rows {
		answer.Scrobbles[i] = entry{
			ID: row.ID, ListenedAt: row.ListenedAt.Unix(), Artist: artist{row.ArtistID, row.Artist},
			Track: track{row.TrackID, row.Title, row.Loved}, Client: row.Client, Source: row.Source, Cover: row.Cover,
		}
		if row.AlbumID != nil {
			answer.Scrobbles[i].Album = &album{*row.AlbumID, *row.Album}
		}
	}
	return r.JSON(http.StatusOK, answer)
}
