package api

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/search"
	"github.com/fmtracker/femme/internal/stats"
	"github.com/fmtracker/femme/internal/text"
)

// The Last.fm 2.0 read methods: profile, history, top lists and lookups by name.
//
// The shapes follow what Pano Scrobbler, multi-scrobbler and pylast parse: numbers are strings,
// missing text is empty and a list is an array even with one item. Values we cannot fill
// (biographies, similar items) are left out rather than faked.

var lastfmItemReads = map[string]func(*lastfmCall, *auth.Identity) error{
	"artist.getinfo": (*lastfmCall).artistInfo,
	"album.getinfo":  (*lastfmCall).albumInfo,
	"track.getinfo":  (*lastfmCall).trackInfo,
	"artist.search":  func(c *lastfmCall, _ *auth.Identity) error { return c.search(lastfmArtist) },
	"album.search":   func(c *lastfmCall, _ *auth.Identity) error { return c.search(lastfmAlbum) },
	"track.search":   func(c *lastfmCall, _ *auth.Identity) error { return c.search(lastfmTrack) },
}

var lastfmUserReads = map[string]func(c *lastfmCall, user *PublicUser, own bool) error{
	"user.getinfo":         func(c *lastfmCall, user *PublicUser, _ bool) error { return c.userInfo(user) },
	"user.getrecenttracks": (*lastfmCall).recentTracks,
	"user.gettopartists":   func(c *lastfmCall, user *PublicUser, _ bool) error { return c.topItems(user, lastfmArtist) },
	"user.gettopalbums":    func(c *lastfmCall, user *PublicUser, _ bool) error { return c.topItems(user, lastfmAlbum) },
	"user.gettoptracks":    func(c *lastfmCall, user *PublicUser, _ bool) error { return c.topItems(user, lastfmTrack) },
	"user.gettoptags":      func(c *lastfmCall, user *PublicUser, _ bool) error { return c.topTags(user) },
	"user.getlovedtracks":  func(c *lastfmCall, user *PublicUser, owner bool) error { return c.lovedTracks(user, owner) },
}

func isLastfmRead(method string) bool {
	return lastfmItemReads[method] != nil || lastfmUserReads[method] != nil
}

func (c *lastfmCall) read(method string) error {
	c.isRead = true
	key, err := c.param("sk")
	if err != nil {
		return err
	}
	var caller *auth.Identity
	if key != nil {
		if caller, err = auth.Authenticate(c.Ctx, c.App.Queries(), *key); err != nil {
			return err
		}
	}
	if caller == nil {
		apiKey, err := c.param("api_key")
		if err != nil {
			return err
		}
		allowed, _, err := c.CountRead(apiKey)
		if err != nil {
			return err
		}
		if !allowed {
			// multi-scrobbler retries only when the message says "rate limit".
			return c.fail(lastfmRateLimited, "rate limit exceeded, try again in a minute")
		}
		if key != nil {
			return c.fail(lastfmBadSession, "invalid session key, please re-authenticate")
		}
	}

	if read := lastfmItemReads[method]; read != nil {
		return read(c, caller)
	}
	name, err := c.param("user")
	if err != nil {
		return err
	}
	if name == nil {
		if caller == nil {
			return c.fail(lastfmMissingParameter, "user is required")
		}
		name = &caller.Username
	}
	user, err := c.visibleUser(caller, *name)
	if user == nil {
		return err
	}
	return lastfmUserReads[method](c, user, isOwner(*user, caller))
}

// visibleUser answers the request itself when it returns nil.
func (c *lastfmCall) visibleUser(caller *auth.Identity, name string) (*PublicUser, error) {
	user, err := findVisible(c.Ctx, c.App.Queries(), name, caller)
	if err == nil && user == nil {
		err = c.fail(lastfmMissingParameter, "User not found")
	}
	return user, err
}

// lastfmKind is an item as Last.fm names it.
type lastfmKind string

const (
	lastfmArtist lastfmKind = "artist"
	lastfmAlbum  lastfmKind = "album"
	lastfmTrack  lastfmKind = "track"
)

func (k lastfmKind) table() catalog.Kind { return catalog.Kind(k + "s") }

type (
	lastfmText struct {
		Mbid string `json:"mbid"`
		Text string `json:"#text"`
	}
	lastfmArtistLink struct {
		Name string `json:"name"`
		Mbid string `json:"mbid"`
		URL  string `json:"url"`
	}
	lastfmImage struct {
		Size string `json:"size"`
		Text string `json:"#text"`
	}
	lastfmDate struct {
		Uts  string `json:"uts"`
		Text string `json:"#text"`
	}
	lastfmTag struct {
		Name  string  `json:"name"`
		Count *string `json:"count,omitzero"`
		URL   string  `json:"url"`
	}
	lastfmTags struct {
		Tag []lastfmTag `json:"tag"`
	}
)

// link is the page of our own API about an item; empty while the server does not know its public
// address.
func (c *lastfmCall) link(kind string, id any) string {
	base := c.App.Config.PublicURL
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/v1/%s/%v", base, kind, id)
}

func (c *lastfmCall) artistLink(id int64, name, mbid string) lastfmArtistLink {
	return lastfmArtistLink{Name: name, Mbid: mbid, URL: c.link("artists", id)}
}

// lastfmSizes are Last.fm's sizes and ours.
var lastfmSizes = [...][2]string{{"small", "small"}, {"medium", "small"}, {"large", "medium"}, {"extralarge", "large"}}

// sameImage is for a cover the user supplied, which has one size.
func sameImage(url string) []lastfmImage {
	out := make([]lastfmImage, len(lastfmSizes))
	for i, name := range lastfmSizes {
		out[i] = lastfmImage{Size: name[0], Text: url}
	}
	return out
}

// images is the album cover, or the artist's picture for something without an album.
func (c *lastfmCall) images(albumID *int64, artistID int64) []lastfmImage {
	base := c.link("art/artists", artistID)
	if albumID != nil {
		base = c.link("art/albums", *albumID)
	}
	out := sameImage("")
	if base != "" {
		for i, name := range lastfmSizes {
			out[i].Text = base + "?size=" + name[1]
		}
	}
	return out
}

func decimal(value int64) string { return strconv.FormatInt(value, 10) }

type lastfmPage struct{ number, limit int64 }

// page falls back to defaults instead of refusing, as Last.fm does, and pylast sends `limit=None`.
func (c *lastfmCall) page(maxLimit int64) (lastfmPage, error) {
	number, err := c.text("page")
	if err != nil {
		return lastfmPage{}, err
	}
	limit, err := c.text("limit")
	return lastfmPage{number: positive(number, 1), limit: min(positive(limit, 50), maxLimit)}, err
}

func positive(text string, fallback int64) int64 {
	value, ok := compat.ParseUint(text, 32)
	if !ok || value == 0 {
		return fallback
	}
	return int64(value)
}

func (p lastfmPage) offset() int64 { return (p.number - 1) * p.limit }

type lastfmPageAttributes struct {
	User       string `json:"user"`
	Page       string `json:"page"`
	PerPage    string `json:"perPage"`
	TotalPages string `json:"totalPages"`
	Total      string `json:"total"`
}

func (p lastfmPage) attributes(user *PublicUser, total int64) lastfmPageAttributes {
	return lastfmPageAttributes{
		User: user.Username, Page: decimal(p.number), PerPage: decimal(p.limit),
		TotalPages: decimal((total + p.limit - 1) / p.limit), Total: decimal(total),
	}
}

func (c *lastfmCall) userInfo(user *PublicUser) error {
	counts, err := c.App.Queries().LastfmReadsTotals(c.Ctx, db.LastfmReadsTotalsParams{CreatedAt: user.CreatedAt, UserID: user.ID})
	if err != nil {
		return err
	}
	type registered struct {
		Unixtime string `json:"unixtime"`
		Text     string `json:"#text"`
	}
	return c.ok(map[string]any{"user": struct {
		Name        string     `json:"name"`
		URL         string     `json:"url"`
		Subscriber  string     `json:"subscriber"`
		Playcount   string     `json:"playcount"`
		ArtistCount string     `json:"artist_count"`
		AlbumCount  string     `json:"album_count"`
		TrackCount  string     `json:"track_count"`
		Registered  registered `json:"registered"`
	}{
		Name: user.Username, URL: c.link("users", user.Username), Subscriber: "0",
		Playcount: counts.Plays, ArtistCount: counts.Artists, AlbumCount: counts.Albums, TrackCount: counts.Tracks,
		Registered: registered{Unixtime: decimal(user.CreatedAt), Text: counts.Registered},
	}})
}

// time reads the parameter `from` or `to`. It returns false when it is not a time.
func (c *lastfmCall) time(name string) (*int64, bool, error) {
	value, err := c.param(name)
	if err != nil || value == nil {
		return nil, true, err
	}
	seconds, ok := parseSeconds(*value)
	return &seconds, ok && seconds >= -maxUnix && seconds <= maxUnix, nil
}

// recentTracks with `extended` replaces the artist's text by an object, as Last.fm does.
func (c *lastfmCall) recentTracks(user *PublicUser, own bool) error {
	flag, err := c.text("extended")
	if err != nil {
		return err
	}
	extended := flag == "1"
	page, err := c.page(200)
	if err != nil {
		return err
	}
	var times [2]*int64
	for i, name := range []string{"from", "to"} {
		var ok bool
		if times[i], ok, err = c.time(name); err != nil {
			return err
		}
		if !ok {
			return c.fail(lastfmMissingParameter, "from and to are Unix times in seconds")
		}
	}
	from, to := times[0], times[1]

	conn, err := c.App.Acquire(c.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	var rows []db.LastfmReadsPlayedRow
	// Only on the first page and outside `limit`, where Last.fm has it too.
	if page.number == 1 {
		playing, err := q.LastfmReadsPlaying(c.Ctx, db.LastfmReadsPlayingParams{UserID: user.ID, To: to, Own: own})
		if err != nil {
			return err
		}
		for _, row := range playing {
			rows = append(rows, db.LastfmReadsPlayedRow(row))
		}
	}
	played, err := q.LastfmReadsPlayed(c.Ctx, db.LastfmReadsPlayedParams{UserID: user.ID, From: from, To: to, Limit: page.limit, Offset: page.offset()})
	if err != nil {
		return err
	}
	rows = append(rows, played...)
	total, err := q.LastfmReadsCountPlayed(c.Ctx, db.LastfmReadsCountPlayedParams{UserID: user.ID, From: from, To: to})
	if err != nil {
		return err
	}

	type nowPlaying struct {
		NowPlaying string `json:"nowplaying"`
	}
	type track struct {
		// First: pylast takes the first `name` anywhere inside the element.
		Name   string        `json:"name"`
		Artist any           `json:"artist"`
		Album  lastfmText    `json:"album"`
		Mbid   string        `json:"mbid"`
		URL    string        `json:"url"`
		Image  []lastfmImage `json:"image"`
		Loved  *string       `json:"loved,omitzero"`
		Date   *lastfmDate   `json:"date,omitzero"`
		Attr   *nowPlaying   `json:"@attr,omitzero"`
	}
	lovesHidden := false
	if extended && !own {
		if lovesHidden, err = hides(c.Ctx, q, user.ID, "loved"); err != nil {
			return err
		}
	}
	tracks := make([]track, len(rows))
	for i := range rows {
		row := &rows[i]
		if lovesHidden {
			row.Loved = "0"
		}
		out := track{
			Name:   row.Title,
			Artist: lastfmText{Mbid: row.ArtistMbid, Text: row.Artist},
			// Clients read this id as a release; ours names a release group, so it stays empty.
			Album: lastfmText{Text: row.Album},
			Mbid:  row.TrackMbid,
			URL:   c.link("tracks", row.TrackID),
		}
		if extended {
			out.Artist, out.Loved = c.artistLink(row.ArtistID, row.Artist, row.ArtistMbid), &row.Loved
		}
		if row.Cover != nil {
			out.Image = sameImage(c.link("art/covers", *row.Cover))
		} else {
			out.Image = c.images(row.AlbumID, row.ArtistID)
		}
		if row.Uts != nil {
			out.Date = &lastfmDate{Uts: *row.Uts, Text: *row.Date}
		} else {
			out.Attr = &nowPlaying{"true"}
		}
		tracks[i] = out
	}
	return c.ok(map[string]any{"recenttracks": struct {
		Track []track              `json:"track"`
		Attr  lastfmPageAttributes `json:"@attr"`
	}{tracks, page.attributes(user, total)}})
}

func (c *lastfmCall) lovedTracks(user *PublicUser, owner bool) error {
	page, err := c.page(1000)
	if err != nil {
		return err
	}
	q := c.App.Queries()
	hidden := false
	if !owner {
		if hidden, err = hides(c.Ctx, q, user.ID, "loved"); err != nil {
			return err
		}
	}
	var total int64
	var rows []db.LastfmReadsLovedRow
	if !hidden {
		if total, err = q.LastfmReadsCountLoved(c.Ctx, user.ID); err != nil {
			return err
		}
		if rows, err = q.LastfmReadsLoved(c.Ctx, db.LastfmReadsLovedParams{UserID: user.ID, Limit: page.limit, Offset: page.offset()}); err != nil {
			return err
		}
	}
	type track struct {
		Name   string           `json:"name"`
		Artist lastfmArtistLink `json:"artist"`
		Mbid   string           `json:"mbid"`
		URL    string           `json:"url"`
		Image  []lastfmImage    `json:"image"`
		Date   lastfmDate       `json:"date"`
	}
	tracks := make([]track, len(rows))
	for i, row := range rows {
		tracks[i] = track{
			Name: row.Title, Artist: c.artistLink(row.ArtistID, row.Artist, row.ArtistMbid), Mbid: row.Mbid,
			URL: c.link("tracks", row.ID), Image: c.images(nil, row.ArtistID), Date: lastfmDate{Uts: row.Uts, Text: row.Date},
		}
	}
	return c.ok(map[string]any{"lovedtracks": struct {
		Track []track              `json:"track"`
		Attr  lastfmPageAttributes `json:"@attr"`
	}{tracks, page.attributes(user, total)}})
}

func (c *lastfmCall) topItems(user *PublicUser, kind lastfmKind) error {
	page, err := c.page(1000)
	if err != nil {
		return err
	}
	// The names of the periods are PostgreSQL intervals.
	since, err := c.param("period")
	if err != nil {
		return err
	}
	if since != nil {
		switch *since {
		case "overall":
			since = nil
		case "7day", "1month", "3month", "6month", "12month":
		default:
			return c.fail(lastfmMissingParameter, "period is overall, 7day, 1month, 3month, 6month or 12month")
		}
	}

	total, rows, err := c.topRows(user.ID, kind, since, page)
	if err != nil {
		return err
	}
	type rank struct {
		Rank string `json:"rank"`
	}
	type item struct {
		Name      string            `json:"name"`
		Playcount string            `json:"playcount"`
		Mbid      string            `json:"mbid"`
		URL       string            `json:"url"`
		Artist    *lastfmArtistLink `json:"artist,omitzero"`
		Image     []lastfmImage     `json:"image"`
		Attr      rank              `json:"@attr"`
	}
	items := make([]item, len(rows))
	for i, row := range rows {
		out := item{
			Name: row.Name, Playcount: row.Plays, Mbid: row.Mbid, URL: c.link(string(kind.table()), row.ID),
			Attr: rank{decimal(page.offset() + int64(i) + 1)},
		}
		if kind != lastfmArtist {
			out.Artist = new(c.artistLink(row.ArtistID, row.Artist, row.ArtistMbid))
		}
		var albumID *int64
		if kind == lastfmAlbum {
			albumID = &row.ID
		}
		out.Image = c.images(albumID, row.ArtistID)
		items[i] = out
	}
	list := struct {
		Artist []item               `json:"artist,omitzero"`
		Album  []item               `json:"album,omitzero"`
		Track  []item               `json:"track,omitzero"`
		Attr   lastfmPageAttributes `json:"@attr"`
	}{Attr: page.attributes(user, total)}
	switch kind {
	case lastfmArtist:
		list.Artist = items
	case lastfmAlbum:
		list.Album = items
	case lastfmTrack:
		list.Track = items
	}
	return c.ok(map[string]any{"top" + string(kind.table()): list})
}

func (c *lastfmCall) topRows(userID int64, kind lastfmKind, since *string, page lastfmPage) (int64, []db.LastfmReadsTopTracksRow, error) {
	q := c.App.Queries()
	var out []db.LastfmReadsTopTracksRow
	switch kind {
	case lastfmArtist:
		total, err := q.LastfmReadsCountArtists(c.Ctx, db.LastfmReadsCountArtistsParams{UserID: userID, Since: since})
		if err != nil {
			return 0, nil, err
		}
		rows, err := q.LastfmReadsTopArtists(c.Ctx, db.LastfmReadsTopArtistsParams{UserID: userID, Since: since, Limit: page.limit, Offset: page.offset()})
		for _, row := range rows {
			out = append(out, db.LastfmReadsTopTracksRow(row))
		}
		return total, out, err
	case lastfmAlbum:
		total, err := q.LastfmReadsCountAlbums(c.Ctx, db.LastfmReadsCountAlbumsParams{UserID: userID, Since: since})
		if err != nil {
			return 0, nil, err
		}
		rows, err := q.LastfmReadsTopAlbums(c.Ctx, db.LastfmReadsTopAlbumsParams{UserID: userID, Since: since, Limit: page.limit, Offset: page.offset()})
		for _, row := range rows {
			out = append(out, db.LastfmReadsTopTracksRow(row))
		}
		return total, out, err
	}
	total, err := q.LastfmReadsCountTracks(c.Ctx, db.LastfmReadsCountTracksParams{UserID: userID, Since: since})
	if err != nil {
		return 0, nil, err
	}
	out, err = q.LastfmReadsTopTracks(c.Ctx, db.LastfmReadsTopTracksParams{UserID: userID, Since: since, Limit: page.limit, Offset: page.offset()})
	return total, out, err
}

// topTags is the genres of what the user plays: nobody tags anything here.
func (c *lastfmCall) topTags(user *PublicUser) error {
	page, err := c.page(1000)
	if err != nil {
		return err
	}
	rows, err := stats.Top(c.Ctx, c.App.Queries(), user.ID, stats.Range{}, stats.Genres, page.limit, 0)
	if err != nil {
		return err
	}
	tags := make([]lastfmTag, len(rows))
	for i, row := range rows {
		tags[i] = lastfmTag{Name: row.Name, Count: new(decimal(row.Plays)), URL: c.link("genres", *row.ID)}
	}
	type attributes struct {
		User string `json:"user"`
	}
	return c.ok(map[string]any{"toptags": struct {
		Tag  []lastfmTag `json:"tag"`
		Attr attributes  `json:"@attr"`
	}{tags, attributes{user.Username}}})
}

// lookup is the item named by `mbid`, or else by name; it answers the request itself when there is
// none and returns nil.
func (c *lastfmCall) lookup(kind lastfmKind) (*int64, error) {
	q := c.App.Queries()
	sentMbid, err := c.param("mbid")
	if err != nil {
		return nil, err
	}
	mbid := scrobbles.ValidMbid(sentMbid)
	if mbid != nil {
		if id, err := catalog.FindByMbid(c.Ctx, q, kind.table(), *mbid); err != nil || id != nil {
			return id, err
		}
	}
	sentArtist, err := c.text("artist")
	if err != nil {
		return nil, err
	}
	artist, named := text.Clean(sentArtist)
	title := ""
	if kind != lastfmArtist {
		sentTitle, err := c.text(string(kind))
		if err != nil {
			return nil, err
		}
		var ok bool
		title, ok = text.Clean(sentTitle)
		named = named && ok
	}
	if named {
		if id, err := catalog.FindByName(c.Ctx, q, kind.table(), artist, title); err != nil || id != nil {
			return id, err
		}
	} else if mbid == nil {
		if kind == lastfmArtist {
			return nil, c.fail(lastfmMissingParameter, "artist or mbid is required")
		}
		return nil, c.fail(lastfmMissingParameter, "artist and "+string(kind)+", or mbid, are required")
	}
	return nil, c.fail(lastfmMissingParameter, "The "+string(kind)+" you supplied could not be found")
}

type lastfmMatch struct {
	Name   string        `json:"name"`
	Artist *string       `json:"artist,omitzero"`
	Mbid   string        `json:"mbid"`
	URL    string        `json:"url"`
	Image  []lastfmImage `json:"image"`
}

type lastfmMatches struct {
	Artist []lastfmMatch `json:"artist,omitzero"`
	Album  []lastfmMatch `json:"album,omitzero"`
	Track  []lastfmMatch `json:"track,omitzero"`
}

type lastfmResults struct {
	// XML readers refuse a prefix that is not declared.
	Attr struct {
		Opensearch string `json:"xmlns:opensearch"`
	} `json:"@attr"`
	Query struct {
		Text        string `json:"#text"`
		Role        string `json:"role"`
		SearchTerms string `json:"searchTerms"`
		StartPage   string `json:"startPage"`
	} `json:"opensearch:Query"`
	TotalResults  string         `json:"opensearch:totalResults"`
	StartIndex    string         `json:"opensearch:startIndex"`
	ItemsPerPage  string         `json:"opensearch:itemsPerPage"`
	ArtistMatches *lastfmMatches `json:"artistmatches,omitzero"`
	AlbumMatches  *lastfmMatches `json:"albummatches,omitzero"`
	TrackMatches  *lastfmMatches `json:"trackmatches,omitzero"`
}

func (c *lastfmCall) search(kind lastfmKind) error {
	page, err := c.page(200)
	if err != nil {
		return err
	}
	sent, err := c.text(string(kind))
	if err != nil {
		return err
	}
	terms, ok := text.Clean(sent)
	if !ok {
		return c.fail(lastfmMissingParameter, string(kind)+" is required")
	}
	var by *string
	if kind == lastfmTrack {
		// Clients send an empty artist when they have none.
		sent, err := c.text("artist")
		if err != nil {
			return err
		}
		if artist, ok := text.Clean(sent); ok {
			by = &artist
		}
	}
	q := c.App.Queries()
	hits, err := search.Search(c.Ctx, q, kind.table(), terms, by, page.limit, page.offset())
	if err != nil {
		return err
	}
	counted := hits
	if len(hits) == 0 && page.number > 1 {
		// A page past the end has no row to carry the total.
		if counted, err = search.Search(c.Ctx, q, kind.table(), terms, by, 1, 0); err != nil {
			return err
		}
	}
	matches := make([]lastfmMatch, len(hits))
	for i := range hits {
		hit := &hits[i]
		match := lastfmMatch{Name: hit.Name, URL: c.link(string(kind.table()), hit.ID)}
		if kind != lastfmArtist {
			match.Artist = &hit.Artist
		}
		var albumID *int64
		if kind == lastfmAlbum {
			albumID = &hit.ID
		} else if hit.Mbid != nil {
			match.Mbid = *hit.Mbid
		}
		match.Image = c.images(albumID, hit.ArtistID)
		matches[i] = match
	}
	var total int64
	if len(counted) > 0 {
		total = counted[0].Total
	}
	var results lastfmResults
	results.Attr.Opensearch = "http://a9.com/-/spec/opensearch/1.1/"
	results.Query.Role, results.Query.SearchTerms, results.Query.StartPage = "request", terms, decimal(page.number)
	results.TotalResults, results.StartIndex, results.ItemsPerPage = decimal(total), decimal(page.offset()), decimal(page.limit)
	switch kind {
	case lastfmArtist:
		results.ArtistMatches = &lastfmMatches{Artist: matches}
	case lastfmAlbum:
		results.AlbumMatches = &lastfmMatches{Album: matches}
	case lastfmTrack:
		results.TrackMatches = &lastfmMatches{Track: matches}
	}
	return c.ok(map[string]any{"results": results})
}

type lastfmCounts struct {
	Playcount     string  `json:"playcount"`
	Listeners     string  `json:"listeners"`
	Userplaycount *string `json:"userplaycount,omitzero"`
}

// playCounts is the plays by every public user, and by `username` when the request names one the
// caller may see, even a private one. Nil when it has answered already.
func (c *lastfmCall) playCounts(caller *auth.Identity, kind lastfmKind, id int64) (*lastfmCounts, error) {
	name, err := c.param("username")
	if err != nil {
		return nil, err
	}
	var userID *int64
	if name != nil {
		user, err := c.visibleUser(caller, *name)
		if user == nil {
			return nil, err
		}
		userID = &user.ID
	}
	q := c.App.Queries()
	var counts lastfmCounts
	switch kind {
	case lastfmArtist:
		row, err := q.LastfmReadsArtistPlays(c.Ctx, db.LastfmReadsArtistPlaysParams{ID: id, UserID: userID})
		if err != nil {
			return nil, err
		}
		counts = lastfmCounts(row)
	case lastfmAlbum:
		row, err := q.LastfmReadsAlbumPlays(c.Ctx, db.LastfmReadsAlbumPlaysParams{ID: id, UserID: userID})
		if err != nil {
			return nil, err
		}
		counts = lastfmCounts(row)
	case lastfmTrack:
		row, err := q.LastfmReadsTrackPlays(c.Ctx, db.LastfmReadsTrackPlaysParams{ID: id, UserID: userID})
		if err != nil {
			return nil, err
		}
		counts = lastfmCounts(row)
	}
	return &counts, nil
}

func (c *lastfmCall) genreTag(id int64, name string) lastfmTag {
	return lastfmTag{Name: name, URL: c.link("genres", id)}
}

func (c *lastfmCall) artistInfo(caller *auth.Identity) error {
	id, err := c.lookup(lastfmArtist)
	if id == nil {
		return err
	}
	counts, err := c.playCounts(caller, lastfmArtist, *id)
	if counts == nil {
		return err
	}
	q := c.App.Queries()
	row, err := q.LastfmReadsArtist(c.Ctx, *id)
	if err != nil {
		return err
	}
	genres, err := q.LastfmReadsArtistGenres(c.Ctx, *id)
	if err != nil {
		return err
	}
	var tags lastfmTags
	for _, genre := range genres {
		tags.Tag = append(tags.Tag, c.genreTag(genre.ID, genre.Name))
	}
	return c.ok(map[string]any{"artist": struct {
		Name  string        `json:"name"`
		Mbid  string        `json:"mbid"`
		URL   string        `json:"url"`
		Image []lastfmImage `json:"image"`
		Stats *lastfmCounts `json:"stats"`
		Tags  lastfmTags    `json:"tags"`
	}{row.Name, row.Mbid, c.link("artists", *id), c.images(nil, *id), counts, tags}})
}

func (c *lastfmCall) albumInfo(caller *auth.Identity) error {
	id, err := c.lookup(lastfmAlbum)
	if id == nil {
		return err
	}
	counts, err := c.playCounts(caller, lastfmAlbum, *id)
	if counts == nil {
		return err
	}
	q := c.App.Queries()
	row, err := q.LastfmReadsAlbum(c.Ctx, *id)
	if err != nil {
		return err
	}
	genres, err := q.LastfmReadsAlbumGenres(c.Ctx, *id)
	if err != nil {
		return err
	}
	var tags lastfmTags
	for _, genre := range genres {
		tags.Tag = append(tags.Tag, c.genreTag(genre.ID, genre.Name))
	}
	return c.ok(map[string]any{"album": struct {
		Name          string        `json:"name"`
		Artist        string        `json:"artist"`
		Mbid          string        `json:"mbid"`
		URL           string        `json:"url"`
		Image         []lastfmImage `json:"image"`
		Listeners     string        `json:"listeners"`
		Playcount     string        `json:"playcount"`
		Userplaycount *string       `json:"userplaycount,omitzero"`
		Tags          lastfmTags    `json:"tags"`
	}{
		row.Title, row.Artist, "", c.link("albums", *id), c.images(id, row.ArtistID),
		counts.Listeners, counts.Playcount, counts.Userplaycount, tags,
	}})
}

func (c *lastfmCall) trackInfo(caller *auth.Identity) error {
	id, err := c.lookup(lastfmTrack)
	if id == nil {
		return err
	}
	counts, err := c.playCounts(caller, lastfmTrack, *id)
	if counts == nil {
		return err
	}
	q := c.App.Queries()
	row, err := q.LastfmReadsTrack(c.Ctx, *id)
	if err != nil {
		return err
	}
	type trackAlbum struct {
		Artist string        `json:"artist"`
		Title  string        `json:"title"`
		Mbid   string        `json:"mbid"`
		URL    string        `json:"url"`
		Image  []lastfmImage `json:"image"`
	}
	var album *trackAlbum
	on, err := q.LastfmReadsAlbumOfTrack(c.Ctx, *id)
	if err == nil {
		album = &trackAlbum{Artist: on.Artist, Title: on.Title, URL: c.link("albums", on.ID), Image: c.images(&on.ID, on.ArtistID)}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	// playCounts has checked that the caller may see this user.
	name, err := c.param("username")
	if err != nil {
		return err
	}
	var loved *string
	if name != nil {
		by, err := q.LastfmReadsLovedBy(c.Ctx, db.LastfmReadsLovedByParams{Username: *name, ID: *id, Viewer: viewer(caller)})
		if err != nil {
			return err
		}
		loved = &by
	}
	genres, err := q.LastfmReadsTrackGenres(c.Ctx, *id)
	if err != nil {
		return err
	}
	var tags lastfmTags
	for _, genre := range genres {
		tags.Tag = append(tags.Tag, c.genreTag(genre.ID, genre.Name))
	}
	return c.ok(map[string]any{"track": struct {
		Name          string           `json:"name"`
		Mbid          string           `json:"mbid"`
		URL           string           `json:"url"`
		Duration      string           `json:"duration"`
		Listeners     string           `json:"listeners"`
		Playcount     string           `json:"playcount"`
		Userplaycount *string          `json:"userplaycount,omitzero"`
		Userloved     *string          `json:"userloved,omitzero"`
		Artist        lastfmArtistLink `json:"artist"`
		Album         *trackAlbum      `json:"album,omitzero"`
		Toptags       lastfmTags       `json:"toptags"`
	}{
		row.Title, row.Mbid, c.link("tracks", *id), row.DurationMs, counts.Listeners, counts.Playcount, counts.Userplaycount, loved,
		c.artistLink(row.ArtistID, row.Artist, row.ArtistMbid), album, tags,
	}})
}
