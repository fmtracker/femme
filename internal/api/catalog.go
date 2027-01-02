package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/search"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) catalogRoutes(router gin.IRoutes) {
	router.GET("/v1/artists/:id", s.handle(showArtist))
	router.GET("/v1/albums/:id", s.handle(showAlbum))
	router.GET("/v1/tracks/:id", s.handle(showTrack))
	router.GET("/v1/artists", s.handle(showArtist))
	router.GET("/v1/albums", s.handle(showAlbum))
	router.GET("/v1/tracks", s.handle(showTrack))
	router.GET("/v1/search", s.handle(searchCatalog))
	router.GET("/v1/artists/:id/top/:kind", s.handle(artistTop))
	router.GET("/v1/albums/:id/tracks", s.handle(albumTracks))
	router.GET("/v1/artists/:id/listeners", s.handle(listListeners(catalog.Artists)))
	router.GET("/v1/albums/:id/listeners", s.handle(listListeners(catalog.Albums)))
	router.GET("/v1/tracks/:id/listeners", s.handle(listListeners(catalog.Tracks)))
	router.GET("/v1/artists/:id/activity", s.handle(itemActivity(catalog.Artists)))
	router.GET("/v1/albums/:id/activity", s.handle(itemActivity(catalog.Albums)))
	router.GET("/v1/tracks/:id/activity", s.handle(itemActivity(catalog.Tracks)))
}

// itemsJSON is a list in an answer that may grow other fields.
type itemsJSON[T any] struct {
	Items []T `json:"items"`
}

// each turns the rows of a query into what an answer shows of them.
func each[From, To any](rows []From, one func(From) To) []To {
	out := make([]To, len(rows))
	for i, row := range rows {
		out[i] = one(row)
	}
	return out
}

func kindNamed(name string) (catalog.Kind, bool) {
	kind := catalog.Kind(name)
	return kind, slices.Contains(kind.Names(), name)
}

// noSuch is the message for a missing artist, album or track.
func noSuch(kind catalog.Kind) string { return "no such " + strings.TrimSuffix(string(kind), "s") }

type genreVotes struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Votes int64  `json:"votes"`
}

type namedItem struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// itemID returns the item in the path, or else the one the query names by `mbid` or by name. Without
// one, this has already answered and returns nil.
func itemID(r *Request, kind catalog.Kind) (*int64, error) {
	q := r.App.Queries()
	if _, inPath := r.gin.Params.Get("id"); inPath {
		id, ok := r.ID("id")
		if !ok {
			return nil, r.Fail(CodeNotFound, "%s", noSuch(kind))
		}
		if kind != catalog.Artists {
			return &id, nil
		}
		id, err := catalog.FollowArtist(r.Ctx, q, id)
		return &id, err
	}
	query, err := r.Query()
	if err != nil {
		return nil, err
	}
	mbid := scrobbles.ValidMbid(query.Ptr("mbid"))
	if mbid != nil {
		if id, err := catalog.FindByMbid(r.Ctx, q, kind, *mbid); err != nil || id != nil {
			return id, err
		}
	}
	nameField, title, titled := "name", "", true
	if kind != catalog.Artists {
		nameField = "artist"
		raw, _ := query.Get("title")
		title, titled = text.Clean(raw)
	}
	raw, _ := query.Get(nameField)
	name, named := text.Clean(raw)
	if named && titled {
		if id, err := catalog.FindByName(r.Ctx, q, kind, name, title); err != nil || id != nil {
			return id, err
		}
	} else if mbid == nil {
		if kind == catalog.Artists {
			return nil, r.Fail(CodeInvalidRequest, "name or mbid is required")
		}
		return nil, r.Fail(CodeInvalidRequest, "artist and title, or mbid, are required")
	}
	return nil, r.Fail(CodeNotFound, "%s", noSuch(kind))
}

// ownHistory is the caller's own history with an item.
type ownHistory struct {
	Plays   int64  `json:"plays"`
	FirstAt *int64 `json:"first_at"`
	LastAt  *int64 `json:"last_at"`
	Loved   bool   `json:"loved"`
}

// personal returns nil unless the caller's token may read their listening.
func personal(r *Request, kind catalog.Kind, id int64) (*ownHistory, error) {
	caller, err := r.Identify("Bearer")
	if err != nil || caller == nil || !caller.Allows(auth.AccessRead) {
		return nil, err
	}
	q := r.App.Queries()
	var you ownHistory
	switch kind {
	case catalog.Artists:
		row, failed := q.APICatalogYouArtist(r.Ctx, db.APICatalogYouArtistParams{UserID: caller.UserID, ID: id})
		you, err = ownHistory(row), failed
	case catalog.Albums:
		row, failed := q.APICatalogYouAlbum(r.Ctx, db.APICatalogYouAlbumParams{UserID: caller.UserID, ID: id})
		you, err = ownHistory(row), failed
	case catalog.Tracks:
		row, failed := q.APICatalogYouTrack(r.Ctx, db.APICatalogYouTrackParams{UserID: caller.UserID, ID: id})
		you, err = ownHistory(row), failed
	}
	return &you, err
}

type artistJSON struct {
	ID        int64        `json:"id"`
	Name      string       `json:"name"`
	Mbid      *string      `json:"mbid"`
	Country   *string      `json:"country"`
	Genres    []genreVotes `json:"genres"`
	Plays     int64        `json:"plays"`
	Listeners int64        `json:"listeners"`
	You       *ownHistory  `json:"you"`
}

func showArtist(r *Request) error {
	id, err := itemID(r, catalog.Artists)
	if err != nil || id == nil {
		return err
	}
	q := r.App.Queries()
	info, err := q.APICatalogArtist(r.Ctx, *id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such artist")
	}
	if err != nil {
		return err
	}
	genres, err := q.APICatalogArtistGenres(r.Ctx, *id)
	if err != nil {
		return err
	}
	counts, err := q.APICatalogListenedArtist(r.Ctx, *id)
	if err != nil {
		return err
	}
	you, err := personal(r, catalog.Artists, *id)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, artistJSON{
		ID:        info.ID,
		Name:      info.Name,
		Mbid:      info.Mbid,
		Country:   info.Country,
		Genres:    each(genres, func(row db.APICatalogArtistGenresRow) genreVotes { return genreVotes(row) }),
		Plays:     counts.Plays,
		Listeners: counts.Listeners,
		You:       you,
	})
}

type albumJSON struct {
	ID          int64        `json:"id"`
	Title       string       `json:"title"`
	Artist      namedItem    `json:"artist"`
	Mbid        *string      `json:"mbid"`
	ReleaseYear *int16       `json:"release_year"`
	Genres      []genreVotes `json:"genres"`
	Plays       int64        `json:"plays"`
	Listeners   int64        `json:"listeners"`
	You         *ownHistory  `json:"you"`
}

func showAlbum(r *Request) error {
	id, err := itemID(r, catalog.Albums)
	if err != nil || id == nil {
		return err
	}
	q := r.App.Queries()
	info, err := q.APICatalogAlbum(r.Ctx, *id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such album")
	}
	if err != nil {
		return err
	}
	genres, err := q.APICatalogAlbumGenres(r.Ctx, *id)
	if err != nil {
		return err
	}
	counts, err := q.APICatalogListenedAlbum(r.Ctx, *id)
	if err != nil {
		return err
	}
	you, err := personal(r, catalog.Albums, *id)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, albumJSON{
		ID:          info.ID,
		Title:       info.Title,
		Artist:      namedItem{info.ArtistID, info.Artist},
		Mbid:        info.Mbid,
		ReleaseYear: info.ReleaseYear,
		Genres:      each(genres, func(row db.APICatalogAlbumGenresRow) genreVotes { return genreVotes(row) }),
		Plays:       counts.Plays,
		Listeners:   counts.Listeners,
		You:         you,
	})
}

// titledItem is an album as part of something else.
type titledItem struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

// albumsOf returns the album each of the tracks was played from most. A track without one is left out.
func albumsOf(r *Request, tracks ...int64) (map[int64]*titledItem, error) {
	rows, err := r.App.Queries().APICatalogTrackAlbums(r.Ctx, tracks)
	albums := make(map[int64]*titledItem, len(rows))
	for _, row := range rows {
		albums[row.TrackID] = &titledItem{row.ID, row.Title}
	}
	return albums, err
}

type trackJSON struct {
	ID          int64        `json:"id"`
	Title       string       `json:"title"`
	Artist      namedItem    `json:"artist"`
	Album       *titledItem  `json:"album"`
	Mbid        *string      `json:"mbid"`
	DurationMs  *int32       `json:"duration_ms"`
	ReleaseYear *int16       `json:"release_year"`
	Genres      []genreVotes `json:"genres"`
	Plays       int64        `json:"plays"`
	Listeners   int64        `json:"listeners"`
	You         *ownHistory  `json:"you"`
}

func showTrack(r *Request) error {
	id, err := itemID(r, catalog.Tracks)
	if err != nil || id == nil {
		return err
	}
	q := r.App.Queries()
	info, err := q.APICatalogTrack(r.Ctx, *id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such track")
	}
	if err != nil {
		return err
	}
	genres, err := q.APICatalogTrackGenres(r.Ctx, *id)
	if err != nil {
		return err
	}
	counts, err := q.APICatalogListenedTrack(r.Ctx, *id)
	if err != nil {
		return err
	}
	you, err := personal(r, catalog.Tracks, *id)
	if err != nil {
		return err
	}
	albums, err := albumsOf(r, *id)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, trackJSON{
		ID:          info.ID,
		Title:       info.Title,
		Artist:      namedItem{info.ArtistID, info.Artist},
		Album:       albums[info.ID],
		Mbid:        info.Mbid,
		DurationMs:  info.DurationMs,
		ReleaseYear: info.ReleaseYear,
		Genres:      each(genres, func(row db.APICatalogTrackGenresRow) genreVotes { return genreVotes(row) }),
		Plays:       counts.Plays,
		Listeners:   counts.Listeners,
		You:         you,
	})
}

type searchHit struct {
	ID     int64      `json:"id"`
	Name   string     `json:"name"`
	Artist *namedItem `json:"artist,omitzero"`
	Mbid   *string    `json:"mbid,omitzero"`
}

func searchCatalog(r *Request) error {
	query, err := r.Query()
	if err != nil {
		return err
	}
	raw, _ := query.Get("q")
	wanted, ok := text.Clean(raw)
	if !ok {
		return r.Fail(CodeInvalidRequest, "q is 1 to 800 bytes of text")
	}
	var by *string
	if raw, given := query.Get("artist"); given {
		name, ok := text.Clean(raw)
		if !ok {
			return r.Fail(CodeInvalidRequest, "artist is 1 to 800 bytes of text")
		}
		by = &name
	}
	kinds := []catalog.Kind{catalog.Artists, catalog.Albums, catalog.Tracks}
	if name, given := query.Get("kind"); given {
		only, ok := kindNamed(name)
		if !ok {
			return r.Fail(CodeInvalidRequest, "kind is artists, albums or tracks")
		}
		kinds = []catalog.Kind{only}
	}
	limit, ok := intParam(query.Ptr("limit"), 10, 1, 50)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 50")
	}

	// A kind that was searched is there even when nothing was found.
	var out struct {
		Artists []searchHit `json:"artists,omitzero"`
		Albums  []searchHit `json:"albums,omitzero"`
		Tracks  []searchHit `json:"tracks,omitzero"`
		Similar bool        `json:"similar,omitzero"`
	}
	hits := make([][]search.Hit, len(kinds))
	if by == nil {
		hits, out.Similar, err = search.Everywhere(r.Ctx, r.App, kinds, wanted, limit)
	} else {
		for i, kind := range kinds {
			if hits[i], err = search.Search(r.Ctx, r.App.Queries(), kind, wanted, by, limit, 0); err != nil {
				break
			}
		}
	}
	if err != nil {
		return err
	}
	for i, kind := range kinds {
		found := each(hits[i], func(hit search.Hit) searchHit {
			one := searchHit{ID: hit.ID, Name: hit.Name, Mbid: hit.Mbid}
			if kind != catalog.Artists {
				one.Artist = &namedItem{hit.ArtistID, hit.Artist}
			}
			return one
		})
		switch kind {
		case catalog.Artists:
			out.Artists = found
		case catalog.Albums:
			out.Albums = found
		case catalog.Tracks:
			out.Tracks = found
		}
	}
	return r.JSON(http.StatusOK, out)
}

// existingItem returns the item in the path when it is there. Otherwise this has already answered 404
// and returns nil.
func existingItem(r *Request, kind catalog.Kind) (*int64, error) {
	id, err := itemID(r, kind)
	if err != nil || id == nil {
		return nil, err
	}
	q := r.App.Queries()
	var found int64
	switch kind {
	case catalog.Artists:
		found, err = q.APICatalogHasArtist(r.Ctx, *id)
	case catalog.Albums:
		found, err = q.APICatalogHasAlbum(r.Ctx, *id)
	case catalog.Tracks:
		found, err = q.APICatalogHasTrack(r.Ctx, *id)
	}
	if err != nil {
		return nil, err
	}
	if found == 0 {
		return nil, r.Fail(CodeNotFound, "%s", noSuch(kind))
	}
	return id, nil
}

type artistTopEntry struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Plays     int64  `json:"plays"`
	Listeners int64  `json:"listeners"`
}

type artistTopTrack struct {
	artistTopEntry
	Album *titledItem `json:"album"`
}

func artistTop(r *Request) error {
	kind := catalog.Kind(r.Param("kind"))
	if kind != catalog.Tracks && kind != catalog.Albums {
		return r.Fail(CodeNotFound, "no such top list")
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 200)
	if !ok {
		return r.Fail(CodeInvalidRequest, "limit is 1 to 200")
	}
	offset, ok := intParam(query.Ptr("offset"), 0, 0, 1_000_000_000)
	if !ok {
		return r.Fail(CodeInvalidRequest, "offset is 0 or more")
	}
	id, err := existingItem(r, catalog.Artists)
	if err != nil || id == nil {
		return err
	}
	q := r.App.Queries()
	page := db.APICatalogTopTracksParams{ID: *id, Limit: limit, Offset: offset}
	if kind == catalog.Albums {
		rows, err := q.APICatalogTopAlbums(r.Ctx, db.APICatalogTopAlbumsParams(page))
		if err != nil {
			return err
		}
		return r.JSON(http.StatusOK, itemsJSON[artistTopEntry]{each(rows, func(row db.APICatalogTopAlbumsRow) artistTopEntry { return artistTopEntry(row) })})
	}
	rows, err := q.APICatalogTopTracks(r.Ctx, page)
	if err != nil {
		return err
	}
	albums, err := albumsOf(r, each(rows, func(row db.APICatalogTopTracksRow) int64 { return row.ID })...)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, itemsJSON[artistTopTrack]{each(rows, func(row db.APICatalogTopTracksRow) artistTopTrack {
		return artistTopTrack{artistTopEntry(row), albums[row.ID]}
	})})
}

type albumTrack struct {
	ID         int64     `json:"id"`
	Title      string    `json:"title"`
	Artist     namedItem `json:"artist"`
	DurationMs *int32    `json:"duration_ms"`
	Plays      int64     `json:"plays"`
	Listeners  int64     `json:"listeners"`
}

// albumTracks answers with the tracks played from an album, most played first.
func albumTracks(r *Request) error {
	id, err := existingItem(r, catalog.Albums)
	if err != nil || id == nil {
		return err
	}
	rows, err := r.App.Queries().APICatalogAlbumTracks(r.Ctx, *id)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, itemsJSON[albumTrack]{each(rows, func(row db.APICatalogAlbumTracksRow) albumTrack {
		return albumTrack{row.ID, row.Title, namedItem{row.ArtistID, row.Artist}, row.DurationMs, row.Plays, row.Listeners}
	})})
}

type monthJSON struct {
	Bucket string `json:"bucket"`
	Plays  int64  `json:"plays"`
}

// itemActivity answers with the plays of an item in each of the last twelve months, oldest first. Those
// of private users are not counted.
func itemActivity(kind catalog.Kind) handler {
	return func(r *Request) error {
		id, err := existingItem(r, kind)
		if err != nil || id == nil {
			return err
		}
		q := r.App.Queries()
		var items []monthJSON
		switch kind {
		case catalog.Artists:
			rows, failed := q.APICatalogActivityArtist(r.Ctx, *id)
			items, err = each(rows, func(row db.APICatalogActivityArtistRow) monthJSON { return monthJSON(row) }), failed
		case catalog.Albums:
			rows, failed := q.APICatalogActivityAlbum(r.Ctx, *id)
			items, err = each(rows, func(row db.APICatalogActivityAlbumRow) monthJSON { return monthJSON(row) }), failed
		case catalog.Tracks:
			rows, failed := q.APICatalogActivityTrack(r.Ctx, *id)
			items, err = each(rows, func(row db.APICatalogActivityTrackRow) monthJSON { return monthJSON(row) }), failed
		}
		if err != nil {
			return err
		}
		return r.JSON(http.StatusOK, itemsJSON[monthJSON]{items})
	}
}

type listenerJSON struct {
	Username    string  `json:"username"`
	DisplayName *string `json:"display_name"`
	Avatar      *string `json:"avatar"`
	Plays       int64   `json:"plays"`
}

// listListeners answers with who played an item most. Private users are never named.
func listListeners(kind catalog.Kind) handler {
	return func(r *Request) error {
		query, err := r.Query()
		if err != nil {
			return err
		}
		limit, ok := intParam(query.Ptr("limit"), 10, 1, 50)
		if !ok {
			return r.Fail(CodeInvalidRequest, "limit is 1 to 50")
		}
		id, err := existingItem(r, kind)
		if err != nil || id == nil {
			return err
		}
		q := r.App.Queries()
		page := db.APICatalogListenersArtistParams{ID: *id, Limit: limit}
		var items []listenerJSON
		switch kind {
		case catalog.Artists:
			rows, failed := q.APICatalogListenersArtist(r.Ctx, page)
			items, err = each(rows, func(row db.APICatalogListenersArtistRow) listenerJSON { return listenerJSON(row) }), failed
		case catalog.Albums:
			rows, failed := q.APICatalogListenersAlbum(r.Ctx, db.APICatalogListenersAlbumParams(page))
			items, err = each(rows, func(row db.APICatalogListenersAlbumRow) listenerJSON { return listenerJSON(row) }), failed
		case catalog.Tracks:
			rows, failed := q.APICatalogListenersTrack(r.Ctx, db.APICatalogListenersTrackParams(page))
			items, err = each(rows, func(row db.APICatalogListenersTrackRow) listenerJSON { return listenerJSON(row) }), failed
		}
		if err != nil {
			return err
		}
		return r.JSON(http.StatusOK, itemsJSON[listenerJSON]{items})
	}
}
