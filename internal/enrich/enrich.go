// Package enrich fills the catalog from MusicBrainz. The matching rules here decide the quality of all
// metadata.
//
// Every step fetches first and then writes its results in one transaction, never holding a transaction
// during HTTP.
package enrich

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/musicbrainz"
	"github.com/fmtracker/femme/internal/redirects"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/text"
	"github.com/fmtracker/femme/internal/upstream"
)

// Enricher looks things up, one after the other.
type Enricher struct {
	app    *app.App
	client musicbrainz.Client
	// genresAfter: genre work that failed is not retried before this.
	genresAfter time.Time
	// seedAfter is when the next genre may be seeded, one a minute.
	seedAfter time.Time
	// dueGenres are the next genres to seed. Finding them reads every play, so this is an hour's worth.
	dueGenres []db.EnrichDueGenresRow
	// genreOffset is where an interrupted import of the genre list continues.
	genreOffset uint64
	// putOff counts lookups that failed because MusicBrainz was busy or unreachable, since the last report.
	putOff   int
	reported time.Time
}

// New returns an Enricher that has not asked anything yet.
func New(a *app.App) *Enricher {
	return &Enricher{app: a, client: musicbrainz.Client{
		HTTP: a.HTTP, MirrorURL: a.Config.MBMirrorURL, PublicURL: a.Config.MBPublicURL, MinInterval: interval(a), Timeout: 10 * time.Second,
	}}
}

func interval(a *app.App) time.Duration {
	return time.Duration(a.Values().MusicbrainzIntervalMS) * time.Millisecond
}

// Tick is one round: the genre list if stale, then one track, one artist and one genre to seed. False
// when there was nothing to do.
func (e *Enricher) Tick(ctx context.Context) (bool, error) {
	e.reportOutage()
	e.client.MinInterval = interval(e.app)
	worked := false
	if !time.Now().Before(e.genresAfter) {
		var err error
		if worked, err = e.syncGenres(ctx); err != nil {
			if err := e.delayGenres(ctx, err); err != nil {
				return false, err
			}
		}
	}
	for _, step := range []func(context.Context) (bool, error){e.enrichTrack, e.enrichArtist} {
		did, err := step(ctx)
		if err != nil {
			return false, err
		}
		worked = worked || did
	}
	if now := time.Now(); !now.Before(e.genresAfter) && !now.Before(e.seedAfter) {
		e.seedAfter = now.Add(60 * time.Second)
		did, err := e.seedGenre(ctx)
		if err != nil {
			if err := e.delayGenres(ctx, err); err != nil {
				return false, err
			}
		}
		worked = worked || did
	}
	return worked, nil
}

// isOutage counts a failure on MusicBrainz's side for the next report. False for any other error.
func (e *Enricher) isOutage(err error) bool {
	if !errors.Is(err, upstream.ErrBusy) && !errors.Is(err, upstream.ErrUnavailable) {
		return false
	}
	e.putOff++
	return true
}

// reportOutage logs one line per five minutes, however many lookups failed.
func (e *Enricher) reportOutage() {
	if e.putOff == 0 || !e.reported.IsZero() && time.Since(e.reported) < 5*time.Minute {
		return
	}
	logx.Warn("enrich", "MusicBrainz is busy or unreachable, lookups put off: %d", e.putOff)
	e.putOff = 0
	e.reported = time.Now()
}

func (e *Enricher) delayGenres(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !e.isOutage(err) {
		logx.Warn("enrich", "genre work failed: %v", err)
	}
	e.genresAfter = time.Now().Add(30 * time.Second)
	return nil
}

func (e *Enricher) getJSON(ctx context.Context, path string, v any) error {
	body, err := e.client.Get(ctx, path)
	if err != nil {
		return err
	}
	if compat.Unmarshal(body, v) != nil {
		return upstream.ErrBadResponse
	}
	return nil
}

// syncGenres imports the genre list when it is missing or 30 days old.
func (e *Enricher) syncGenres(ctx context.Context) (bool, error) {
	q := e.app.Queries()
	if fresh, err := q.EnrichGenresFresh(ctx); err != nil || fresh {
		return false, err
	}
	// The public service answers 503 often enough that twenty pages in a row rarely succeed, so each
	// page is stored as it arrives and a failure resumes there.
	for {
		var page genrePage
		if err := e.getJSON(ctx, fmt.Sprintf("/ws/2/genre/all?limit=100&offset=%d&fmt=json", e.genreOffset), &page); err != nil {
			return false, err
		}
		names, mbids := make([]string, len(page.Genres)), make([]string, len(page.Genres))
		for i, one := range page.Genres {
			names[i], mbids[i] = one.Name, one.ID
		}
		if err := q.EnrichStoreGenrePage(ctx, db.EnrichStoreGenrePageParams{Names: names, Mbids: mbids}); err != nil {
			return false, err
		}
		e.genreOffset += uint64(len(page.Genres))
		if len(page.Genres) == 0 || e.genreOffset >= page.Count {
			if err := q.EnrichGenresDone(ctx); err != nil {
				return false, err
			}
			e.genreOffset = 0
			return true, nil
		}
	}
}

// inTransaction runs work, whose changes are kept when it returns true.
func inTransaction(ctx context.Context, conn *pgxpool.Conn, work func(q *db.Queries) (bool, error)) error {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if keep, err := work(db.New(tx)); err != nil || !keep {
		return err
	}
	return tx.Commit(ctx)
}

// seedGenre imports the artists MusicBrainz tags with the most played genre not seeded in 90 days, so
// there is something to recommend while few people are here. Known artists are left alone.
func (e *Enricher) seedGenre(ctx context.Context) (bool, error) {
	if len(e.dueGenres) == 0 {
		var err error
		if e.dueGenres, err = e.app.Queries().EnrichDueGenres(ctx); err != nil || len(e.dueGenres) == 0 {
			return false, err
		}
	}
	due := e.dueGenres[0]
	var search artistSearch
	if err := e.getJSON(ctx, searchPath("artist", phrase("tag", due.Name), "100"), &search); err != nil {
		return false, err
	}

	conn, err := e.app.Acquire(ctx)
	if err != nil {
		return false, err
	}
	defer conn.Release()
	err = inTransaction(ctx, conn, func(q *db.Queries) (bool, error) {
		for _, found := range search.Artists {
			name, ok := text.Clean(found.Name)
			if !ok || len(found.ID) != 36 {
				continue
			}
			id, err := q.EnrichSeedArtist(ctx, db.EnrichSeedArtistParams{Name: name, Mbid: found.ID, Country: twoLetters(found.Country)})
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return false, err
			}
			// Only tags that are genres we know.
			names, votes := votesOf(found.Tags)
			if err := q.EnrichSeedArtistGenres(ctx, db.EnrichSeedArtistGenresParams{ArtistID: id, Names: names, Votes: votes}); err != nil {
				return false, err
			}
		}
		return true, q.EnrichGenreSeeded(ctx, due.ID)
	})
	if err != nil {
		return false, err
	}
	e.dueGenres = e.dueGenres[1:]
	return true, nil
}

type match struct {
	recording recording
	date      string
}

func (e *Enricher) enrichTrack(ctx context.Context) (bool, error) {
	track, err := e.app.Queries().EnrichDueTrack(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := e.matchTrack(ctx, track); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if !e.isOutage(err) {
			logx.Warn("enrich", "track %d: %v", track.ID, err)
		}
		if err := e.app.Queries().EnrichPutOffTrack(ctx, track.ID); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (e *Enricher) lookUp(ctx context.Context, id string) (recording, error) {
	var found recording
	path, err := lookupPath("recording", id, recordingIncludes)
	if err != nil {
		return found, err
	}
	return found, e.getJSON(ctx, path, &found)
}

// find returns nil when MusicBrainz does not know the track.
func (e *Enricher) find(ctx context.Context, track db.EnrichDueTrackRow) (*match, error) {
	if track.Mbid != nil {
		// A client's recording id is trusted only when its names agree with ours.
		found, err := e.lookUp(ctx, *track.Mbid)
		if err != nil && !errors.Is(err, upstream.ErrNotFound) {
			return nil, err
		}
		if err == nil {
			ours, err := isOurs(ctx, e.app.Queries(), track, found)
			if err != nil {
				return nil, err
			}
			if ours {
				return &match{found, found.FirstReleaseDate}, nil
			}
		}
	}
	queries := []string{phrase("recording", track.Title) + " AND " + phrase("artist", track.Artist)}
	if track.Album != nil { // with the album first
		queries = []string{queries[0] + " AND " + phrase("release", *track.Album), queries[0]}
	}
	want := wanted{title: track.Title, artist: track.Artist, album: track.Album, durationMs: track.DurationMs}
	for _, query := range queries {
		var search recordingSearch
		if err := e.getJSON(ctx, searchPath("recording", query, "25"), &search); err != nil {
			return nil, err
		}
		picked, err := pickFrom(ctx, e.app.Queries(), want, search.Recordings)
		if err != nil {
			return nil, err
		}
		if picked < 0 {
			continue
		}
		hit := search.Recordings[picked]
		found, err := e.lookUp(ctx, hit.ID)
		if err != nil {
			return nil, err
		}
		return &match{found, hit.FirstReleaseDate}, nil
	}
	return nil, nil
}

func (e *Enricher) matchTrack(ctx context.Context, track db.EnrichDueTrackRow) error {
	found, err := e.find(ctx, track)
	if err != nil {
		return err
	}
	conn, err := e.app.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	return inTransaction(ctx, conn, func(q *db.Queries) (bool, error) {
		// An admin who merges or renames takes the same rows in another order.
		if err := q.EnrichLockCatalog(ctx); err != nil {
			return false, err
		}
		// The users first, as in every write.
		if err := q.EnrichTrackListeners(ctx, track.ID); err != nil {
			return false, err
		}
		// An admin may have set or merged it while MusicBrainz was asked.
		if open, err := q.EnrichHoldTrack(ctx, track.ID); err != nil || open != 1 {
			return false, err
		}
		if found != nil {
			return true, storeMatch(ctx, q, track, *found)
		}
		// What an earlier lookup or a client said was wrong.
		if err := q.EnrichClearTrackGenres(ctx, track.ID); err != nil {
			return false, err
		}
		if err := q.EnrichTrackNoMatch(ctx, track.ID); err != nil {
			return false, err
		}
		return true, q.EnrichUnmatchedTrackGenres(ctx, db.EnrichUnmatchedTrackGenresParams{TrackID: track.ID, ArtistID: track.ArtistID})
	})
}

func storeMatch(ctx context.Context, q *db.Queries, track db.EnrichDueTrackRow, found match) error {
	r := found.recording
	group, err := ourGroup(ctx, q, track.Album, r)
	if err != nil {
		return err
	}
	date := found.date
	if date == "" {
		date = r.FirstReleaseDate
	}
	if date == "" && group != nil {
		date = group.FirstReleaseDate
	}
	if err := q.EnrichStoreTrack(ctx, db.EnrichStoreTrackParams{ID: track.ID, Mbid: r.ID, DurationMs: scrobbles.ValidDuration(r.Length), ReleaseYear: year(date)}); err != nil {
		return err
	}
	if group != nil {
		if err := q.EnrichStoreAlbum(ctx, db.EnrichStoreAlbumParams{ID: *track.AlbumID, Mbid: group.ID, ReleaseYear: year(group.FirstReleaseDate)}); err != nil {
			return err
		}
	}

	if len(r.ArtistCredit) > 0 {
		first := r.ArtistCredit[0]
		keys, err := q.EnrichMatchKeys(ctx, []string{first.Name, first.Artist.Name, track.Artist})
		if err != nil {
			return err
		}
		if keys[0] == keys[2] || keys[1] == keys[2] {
			if err := q.EnrichNameArtist(ctx, db.EnrichNameArtistParams{ID: track.ArtistID, Mbid: first.Artist.ID}); err != nil {
				return err
			}
		}
	}

	if err := q.EnrichClearTrackGenres(ctx, track.ID); err != nil {
		return err
	}
	genres := trackGenres(r, group)
	if genres == nil {
		return q.EnrichTrackGenresOfArtist(ctx, db.EnrichTrackGenresOfArtistParams{TrackID: track.ID, ArtistID: track.ArtistID})
	}
	names, votes := votesOf(genres)
	if len(names) == 0 {
		return nil
	}
	if err := q.EnrichNewGenres(ctx, names); err != nil {
		return err
	}
	return q.EnrichStoreTrackGenres(ctx, db.EnrichStoreTrackGenresParams{ID: track.ID, Names: names, Votes: votes})
}

// ourGroup is the release group of our album, if the recording is on it.
func ourGroup(ctx context.Context, q *db.Queries, album *string, r recording) (*releaseGroup, error) {
	if album == nil {
		return nil, nil
	}
	keys, err := q.EnrichMatchKeys(ctx, append([]string{*album}, albumTitles(r)...))
	if err != nil {
		return nil, err
	}
	for i, one := range r.Releases {
		if one.Group != nil && keys[i+1] == keys[0] {
			return one.Group, nil
		}
	}
	return nil, nil
}

// trackGenres are the recording's genres, else a release group's, ours first. Nil, for the artist's,
// when none has votes.
func trackGenres(r recording, ours *releaseGroup) []genre {
	if voted(r.Genres) {
		return r.Genres
	}
	if ours != nil && voted(ours.Genres) {
		return ours.Genres
	}
	for _, one := range r.Releases {
		if one.Group != nil && voted(one.Group.Genres) {
			return one.Group.Genres
		}
	}
	return nil
}

func (e *Enricher) enrichArtist(ctx context.Context) (bool, error) {
	q := e.app.Queries()
	artist, err := q.EnrichDueArtist(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = e.storeArtist(ctx, artist.ID, artist.Mbid)
	switch {
	case err == nil:
		return true, nil
	case ctx.Err() != nil:
		return false, ctx.Err()
	case errors.Is(err, upstream.ErrNotFound):
		err = q.EnrichArtistNoMatch(ctx, artist.ID)
	default:
		if !e.isOutage(err) {
			logx.Warn("enrich", "artist %d: %v", artist.ID, err)
		}
		err = q.EnrichPutOffArtist(ctx, artist.ID)
	}
	return err == nil, err
}

func (e *Enricher) storeArtist(ctx context.Context, askedID int64, askedMbid string) error {
	path, err := lookupPath("artist", askedMbid, "?inc=aliases+genres&fmt=json")
	if err != nil {
		return err
	}
	var info artistInfo
	if err := e.getJSON(ctx, path, &info); err != nil {
		return err
	}
	conn, err := e.app.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	// MusicBrainz answers with another id when it has merged two artists.
	mbid := scrobbles.ValidMbid(info.ID)
	if mbid == nil {
		mbid = &askedMbid
	}
	if err := db.New(conn).EnrichArtistMbid(ctx, db.EnrichArtistMbidParams{ID: askedID, Mbid: *mbid}); err != nil {
		return err
	}
	aliases := make([]string, len(info.Aliases))
	for i, alias := range info.Aliases {
		aliases[i] = alias.Name
	}
	// Before the artist counts as done, so a failure is tried again.
	if err := redirects.Join(ctx, conn, *mbid, info.Name, aliases); err != nil {
		return err
	}

	return inTransaction(ctx, conn, func(q *db.Queries) (bool, error) {
		if err := q.EnrichLockCatalog(ctx); err != nil {
			return false, err
		}
		id, err := catalog.FollowArtist(ctx, q, askedID)
		if err != nil {
			return false, err
		}
		// The users first, as in every write.
		if err := q.EnrichArtistListeners(ctx, id); err != nil {
			return false, err
		}
		// What an admin has set stays, also when this artist became another name of one like that.
		if open, err := q.EnrichStoreArtist(ctx, db.EnrichStoreArtistParams{ID: id, Country: info.countryCode()}); err != nil || open != 1 {
			return false, err
		}
		if err := q.EnrichClearArtistGenres(ctx, id); err != nil {
			return false, err
		}
		if names, votes := votesOf(info.Genres); len(names) > 0 {
			if err := q.EnrichNewGenres(ctx, names); err != nil {
				return false, err
			}
			if err := q.EnrichStoreArtistGenres(ctx, db.EnrichStoreArtistGenresParams{ID: id, Names: names, Votes: votes}); err != nil {
				return false, err
			}
		}
		return true, q.EnrichSpreadArtistGenres(ctx, id)
	})
}

func voted(genres []genre) bool {
	for _, one := range genres {
		if one.Count > 0 {
			return true
		}
	}
	return false
}

// votesOf returns the genres with votes and a usable name.
func votesOf(genres []genre) (names []string, votes []int32) {
	for _, one := range genres {
		if _, ok := text.Clean(one.Name); one.Count > 0 && ok {
			names = append(names, one.Name)
			votes = append(votes, int32(min(one.Count, math.MaxInt32)))
		}
	}
	return names, votes
}
