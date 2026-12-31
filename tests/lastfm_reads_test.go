package tests

import (
	"net/http"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/config"
)

type lastfmError struct {
	Error   uint8  `json:"error"`
	Message string `json:"message"`
}

type lastfmText struct {
	MBID string `json:"mbid"`
	Text string `json:"#text"`
}

type lastfmNamed struct {
	Name string `json:"name"`
	MBID string `json:"mbid"`
}

type lastfmImage struct {
	Size string `json:"size"`
	Text string `json:"#text"`
}

type lastfmPage struct {
	User       string `json:"user"`
	Page       string `json:"page"`
	PerPage    string `json:"perPage"`
	TotalPages string `json:"totalPages"`
	Total      string `json:"total"`
}

type lastfmRecent[Artist any] struct {
	RecentTracks struct {
		Track []struct {
			Name   string        `json:"name"`
			Artist Artist        `json:"artist"`
			Album  lastfmText    `json:"album"`
			MBID   string        `json:"mbid"`
			Image  []lastfmImage `json:"image"`
			Date   *struct {
				UTS  string `json:"uts"`
				Text string `json:"#text"`
			} `json:"date"`
			Attributes *struct {
				NowPlaying string `json:"nowplaying"`
			} `json:"@attr"`
		} `json:"track"`
		Attributes lastfmPage `json:"@attr"`
	} `json:"recenttracks"`
}

type lastfmItem struct {
	Name       string        `json:"name"`
	PlayCount  string        `json:"playcount"`
	Artist     *lastfmNamed  `json:"artist"`
	Image      []lastfmImage `json:"image"`
	Attributes struct {
		Rank string `json:"rank"`
	} `json:"@attr"`
}

type lastfmTags struct {
	Tag []struct {
		Name string `json:"name"`
	} `json:"tag"`
}

// lastfmGet calls a method as Pano Scrobbler and multi-scrobbler do: GET with JSON.
func lastfmGet(s *server, query string) response {
	s.t.Helper()
	return s.request(http.MethodGet, "/2.0/?api_key=any&format=json&"+query, "")
}

func lastfmRead[T any](s *server, query string) T {
	s.t.Helper()
	return parse[T](s.t, s.want(200, lastfmGet(s, query)))
}

func lastfmFails(s *server, code uint8, query string) {
	s.t.Helper()
	status := 400
	if code == 9 {
		status = 403
	}
	equal(s.t, code, parse[lastfmError](s.t, s.want(status, lastfmGet(s, query))).Error)
}

type nativePlay struct {
	Artist     string  `json:"artist"`
	Title      string  `json:"title"`
	Album      *string `json:"album"`
	ListenedAt int64   `json:"listened_at"`
}

func sendPlays(s *server, user user, plays ...nativePlay) {
	s.t.Helper()
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": plays}))
}

var threePlays = []nativePlay{
	{"Portishead", "Roads", new("Dummy"), 1_700_000_000},
	{"Portishead", "Glory Box", new("Dummy"), 1_700_000_300},
	{"AC/DC & <Friends>", "Loose", nil, 1_700_000_600},
}

func TestRecentTracksPageThroughTheHistoryWithThePlayingTrackFirst(t *testing.T) {
	s := start(t, func(c *config.Config) { c.PublicURL = "https://api.example" })
	user := s.user("Fay")
	sendPlays(s, user, threePlays...)
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "Björk", "title": "Jóga"}))

	first := lastfmRead[lastfmRecent[lastfmText]](s, "method=user.getRecentTracks&user=fay&limit=2").RecentTracks
	equal(t, 3, len(first.Track))
	equal(t, "Jóga", first.Track[0].Name)
	equal(t, "true", first.Track[0].Attributes.NowPlaying)
	equal(t, nil, first.Track[0].Date)
	equal(t, "Loose", first.Track[1].Name)
	equal(t, "", first.Track[1].Album.Text)
	equal(t, nil, first.Track[1].Attributes)
	equal(t, "Glory Box", first.Track[2].Name)
	equal(t, "Portishead", first.Track[2].Artist.Text)
	equal(t, "Dummy", first.Track[2].Album.Text)
	equal(t, "1700000300", first.Track[2].Date.UTS)
	equal(t, "14 Nov 2023, 22:18", first.Track[2].Date.Text)
	equal(t, "extralarge", first.Track[2].Image[3].Size)
	equal(t, "https://api.example/v1/art/albums/1?size=large", first.Track[2].Image[3].Text)
	equal(t, lastfmPage{User: "Fay", Page: "1", PerPage: "2", TotalPages: "2", Total: "3"}, first.Attributes)

	second := lastfmRead[lastfmRecent[lastfmText]](s, "method=user.getRecentTracks&user=fay&limit=2&page=2").RecentTracks
	equal(t, 1, len(second.Track))
	equal(t, "Roads", second.Track[0].Name)

	// `from` is included and `to` is not; a range in the past has nothing playing.
	between := lastfmRead[lastfmRecent[lastfmNamed]](s, "method=user.getRecentTracks&user=fay&from=1700000000&to=1700000600&extended=1").RecentTracks
	equal(t, 2, len(between.Track))
	equal(t, "Portishead", between.Track[0].Artist.Name)
	equal(t, "2", between.Attributes.Total)
}

func TestAUserWithoutPlaysHasAnEmptyListAndNoPages(t *testing.T) {
	s := start(t, nil)
	s.user("gil")
	recent := lastfmRead[lastfmRecent[lastfmText]](s, "method=user.getRecentTracks&user=gil").RecentTracks
	equal(t, 0, len(recent.Track))
	equal(t, "0", recent.Attributes.TotalPages)
}

func TestRecentTracksInXMLPutAttributesWherePylastReadsThem(t *testing.T) {
	s := start(t, nil)
	user := s.user("hal")
	sendPlays(s, user, threePlays[2])
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": "T", "album": "B"}))

	// pylast posts its reads.
	r := s.want(200, s.request(http.MethodPost, "/2.0/", "method=user.getRecentTracks&api_key=any&user=hal&limit=1", formType))
	const images = `      <image size="small"></image>
      <image size="medium"></image>
      <image size="large"></image>
      <image size="extralarge"></image>
`
	equal(t, `<?xml version='1.0' encoding='utf-8'?>
<lfm status="ok">
  <recenttracks user="hal" page="1" perPage="1" totalPages="1" total="1">
    <track nowplaying="true">
      <name>T</name>
      <artist mbid="">A</artist>
      <album mbid="">B</album>
      <mbid></mbid>
      <url></url>
`+images+`    </track>
    <track>
      <name>Loose</name>
      <artist mbid="">AC/DC &amp; &lt;Friends&gt;</artist>
      <album mbid=""></album>
      <mbid></mbid>
      <url></url>
`+images+`      <date uts="1700000600">14 Nov 2023, 22:23</date>
    </track>
  </recenttracks>
</lfm>
`, r.body)
}

func TestTopListsRankByPlaysWithinThePeriod(t *testing.T) {
	s := start(t, nil)
	user := s.user("ida")
	sendPlays(s, user, threePlays...)
	yesterday := time.Now().Unix() - 86_400
	sendPlays(s, user, nativePlay{"Björk", "Jóga", new("Homogenic"), yesterday})

	type artists struct {
		TopArtists struct {
			Artist     []lastfmItem `json:"artist"`
			Attributes lastfmPage   `json:"@attr"`
		} `json:"topartists"`
	}
	first := lastfmRead[artists](s, "method=user.getTopArtists&user=ida&limit=1").TopArtists
	equal(t, 1, len(first.Artist))
	equal(t, "Portishead", first.Artist[0].Name)
	equal(t, "2", first.Artist[0].PlayCount)
	equal(t, "3", first.Attributes.Total)
	next := lastfmRead[artists](s, "method=user.getTopArtists&user=ida&limit=1&page=2").TopArtists
	equal(t, "AC/DC & <Friends>", next.Artist[0].Name)
	equal(t, "2", next.Artist[0].Attributes.Rank)
	past := lastfmRead[artists](s, "method=user.getTopArtists&user=ida&limit=1&page=9").TopArtists
	equal(t, 0, len(past.Artist))
	equal(t, "3", past.Attributes.Total)

	week := lastfmRead[artists](s, "method=user.getTopArtists&user=ida&period=7day").TopArtists
	equal(t, 1, len(week.Artist))
	equal(t, "Björk", week.Artist[0].Name)

	// A play without an album is in no album list.
	albums := lastfmRead[struct {
		TopAlbums struct {
			Album      []lastfmItem `json:"album"`
			Attributes lastfmPage   `json:"@attr"`
		} `json:"topalbums"`
	}](s, "method=user.getTopAlbums&user=ida").TopAlbums
	equal(t, 2, len(albums.Album))
	equal(t, "Dummy", albums.Album[0].Name)
	equal(t, "Portishead", albums.Album[0].Artist.Name)

	// pylast sends the text None when no limit is given.
	tracks := lastfmRead[struct {
		TopTracks struct {
			Track      []lastfmItem `json:"track"`
			Attributes lastfmPage   `json:"@attr"`
		} `json:"toptracks"`
	}](s, "method=user.getTopTracks&user=ida&period=12month&limit=None").TopTracks
	equal(t, 1, len(tracks.Track))
	equal(t, "Jóga", tracks.Track[0].Name)
	equal(t, "50", tracks.Attributes.PerPage)

	lastfmFails(s, 6, "method=user.getTopTracks&user=ida&period=2week")
}

func TestASessionKeyNamesItsUserOpensAPrivateProfileAndHasNoReadLimit(t *testing.T) {
	s := start(t, func(c *config.Config) { c.AnonRate = 2 })
	user := s.user("jan")
	sendPlays(s, user, threePlays...)
	s.want(200, s.json(http.MethodPatch, "/v1/me", user.token, object{"is_private": true}))

	query := "method=user.getInfo&sk=" + s.newToken(user.id, auth.TokenLastfm)
	for range 4 {
		info := lastfmRead[struct {
			User struct {
				Name        string `json:"name"`
				PlayCount   string `json:"playcount"`
				ArtistCount string `json:"artist_count"`
				AlbumCount  string `json:"album_count"`
				TrackCount  string `json:"track_count"`
				Registered  struct {
					UnixTime string `json:"unixtime"`
				} `json:"registered"`
			} `json:"user"`
		}](s, query).User
		equal(t, "jan", info.Name)
		equal(t, "3", info.PlayCount)
		equal(t, "2", info.ArtistCount)
		equal(t, "1", info.AlbumCount)
		equal(t, "3", info.TrackCount)
	}

	other := s.user("kim")
	lastfmFails(s, 6, "method=user.getInfo&user=jan&sk="+s.newToken(other.id, auth.TokenLastfm))
	lastfmFails(s, 6, "method=user.getRecentTracks&user=jan")
	lastfmFails(s, 9, "method=user.getInfo&sk=00000000000000000000000000000000")

	// Both APIs share one allowance, which the two reads above used up.
	limited := lastfmGet(s, "method=user.getInfo&user=kim")
	equal(t, 29, parse[lastfmError](t, limited).Error)
	equal(t, "60", limited.header("Retry-After"))
	s.want(429, s.request(http.MethodGet, "/v1/users/kim", ""))
}

func TestArtistsAlbumsAndTracksAreFoundByNameOrMusicBrainzID(t *testing.T) {
	s := start(t, func(c *config.Config) { c.PublicURL = "https://api.example" })
	user := s.user("lea")
	sendPlays(s, user, threePlays...)
	sendPlays(s, s.user("max"), threePlays[0])
	s.Exec("update tracks set duration_ms = 304000, mbid = '7ff4bb2c-8dbb-4c71-9b1b-1b2e2a2bc4dd' where title = 'Roads'")
	s.Exec("insert into genres (name) values ('trip hop')")
	s.Exec("insert into track_genres select t.id, g.id, 3 from tracks t, genres g where t.title = 'Roads'")
	s.Exec("insert into artist_genres select a.id, g.id, 3 from artists a, genres g where a.name = 'Portishead'")

	type track struct {
		Track struct {
			Name          string      `json:"name"`
			Duration      string      `json:"duration"`
			Listeners     string      `json:"listeners"`
			PlayCount     string      `json:"playcount"`
			UserPlayCount *string     `json:"userplaycount"`
			Artist        lastfmNamed `json:"artist"`
			Album         *struct {
				Artist string `json:"artist"`
				Title  string `json:"title"`
			} `json:"album"`
			TopTags lastfmTags `json:"toptags"`
		} `json:"track"`
	}
	for _, which := range []string{"artist=portishead&track=ROADS", "mbid=7ff4bb2c-8dbb-4c71-9b1b-1b2e2a2bc4dd"} {
		found := lastfmRead[track](s, "method=track.getInfo&username=lea&"+which).Track
		equal(t, "Roads", found.Name)
		equal(t, "304000", found.Duration)
		equal(t, "2", found.Listeners)
		equal(t, "2", found.PlayCount)
		equal(t, "1", *found.UserPlayCount)
		equal(t, "Portishead", found.Artist.Name)
		equal(t, "Dummy", found.Album.Title)
		equal(t, "trip hop", found.TopTags.Tag[0].Name)
	}
	loose := lastfmRead[track](s, "method=track.getInfo&artist=AC%2FDC%20%26%20%3CFriends%3E&track=Loose").Track
	equal(t, nil, loose.Album)
	equal(t, nil, loose.UserPlayCount)

	artist := lastfmRead[struct {
		Artist struct {
			Name  string `json:"name"`
			URL   string `json:"url"`
			Stats struct {
				Listeners string `json:"listeners"`
				PlayCount string `json:"playcount"`
			} `json:"stats"`
			Tags lastfmTags `json:"tags"`
		} `json:"artist"`
	}](s, "method=artist.getInfo&artist=PORTISHEAD").Artist
	equal(t, "Portishead", artist.Name)
	equal(t, "https://api.example/v1/artists/1", artist.URL)
	equal(t, "3", artist.Stats.PlayCount)
	equal(t, "trip hop", artist.Tags.Tag[0].Name)

	album := lastfmRead[struct {
		Album struct {
			Name      string     `json:"name"`
			Artist    string     `json:"artist"`
			PlayCount string     `json:"playcount"`
			Tags      lastfmTags `json:"tags"`
		} `json:"album"`
	}](s, "method=album.getInfo&artist=Portishead&album=dummy").Album
	equal(t, "Portishead", album.Artist)
	equal(t, "3", album.PlayCount)
	equal(t, "trip hop", album.Tags.Tag[0].Name)

	tags := lastfmRead[struct {
		TopTags struct {
			Tag []struct {
				Name  string `json:"name"`
				Count string `json:"count"`
			} `json:"tag"`
		} `json:"toptags"`
	}](s, "method=user.getTopTags&user=lea").TopTags.Tag
	equal(t, 1, len(tags))
	equal(t, "1", tags[0].Count)

	for _, query := range []string{
		"method=track.getInfo&artist=Portishead&track=Nothing",
		"method=track.getInfo&artist=Portishead",
		"method=artist.getInfo",
		"method=artist.getInfo&artist=%00",
		"method=artist.getInfo&artist=Portishead&username=nobody",
		"method=user.getInfo",
		"method=user.getInfo&user=%ff",
		"method=user.getRecentTracks&user=lea&from=soon",
	} {
		lastfmFails(s, 6, query)
	}
}

func TestNamesXMLCannotHoldAreReplaced(t *testing.T) {
	s := start(t, nil)
	sendPlays(s, s.user("max"), nativePlay{"Portishead", "Roads", new("Dummy\uffff\ufffe \u0fff\U0001f3bf"), 1_700_000_000})
	r := s.want(200, s.request(http.MethodGet, "/2.0/?api_key=any&method=track.getInfo&artist=portishead&track=roads", ""))
	contains(t, r.body, "<title>Dummy\ufffd\ufffd \u0fff\U0001f3bf</title>")
}

func TestAPlayerCanClearWhatIsPlaying(t *testing.T) {
	s := start(t, nil)
	user := s.user("nia")
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "A", "title": "T"}))
	r := s.want(200, s.request(http.MethodPost, "/2.0/", "method=track.removeNowPlaying&api_key=any&format=json&sk="+user.token, formType))
	equal(t, "{}", r.body)
	s.Expect(0, "select count(*) from now_playing")
}

func TestNativeHistoryTakesATimeRange(t *testing.T) {
	s := start(t, nil)
	sendPlays(s, s.user("oda"), threePlays...)
	type history struct {
		Scrobbles []struct {
			ListenedAt int64 `json:"listened_at"`
		} `json:"scrobbles"`
		Next *string `json:"next" femme:"required"`
	}
	const path = "/v1/users/oda/scrobbles?from=1700000000&to=1700000600&limit=1"
	first := parse[history](t, s.request(http.MethodGet, path, ""))
	equal(t, 1_700_000_300, first.Scrobbles[0].ListenedAt)
	last := parse[history](t, s.request(http.MethodGet, path+"&before="+*first.Next, ""))
	equal(t, 1_700_000_000, last.Scrobbles[0].ListenedAt)
	equal(t, nil, last.Next)
}
