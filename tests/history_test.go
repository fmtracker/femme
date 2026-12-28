package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/imports"
)

type named struct {
	ID     int64 `json:"id"`
	Artist struct {
		Name string `json:"name"`
	} `json:"artist"`
	Track struct {
		Title string `json:"title"`
		Loved bool   `json:"loved"`
	} `json:"track"`
	Album *struct {
		Title string `json:"title"`
	} `json:"album" femme:"required"`
	ListenedAt int64   `json:"listened_at"`
	Source     string  `json:"source"`
	Cover      *string `json:"cover" femme:"required"`
}

// history is the user's plays, the latest first.
func (s *server) history(user user) []named {
	s.t.Helper()
	return read[struct {
		Scrobbles []named `json:"scrobbles"`
	}](s, "/v1/users/"+user.name+"/scrobbles?limit=200", user.token).Scrobbles
}

func (s *server) play(user user, items ...object) {
	s.t.Helper()
	response := s.want(200, s.json(http.MethodPost, "/v1/scrobbles", user.token, object{"scrobbles": items}))
	equal(s.t, 0, parse[struct {
		Ignored int64 `json:"ignored"`
	}](s.t, response).Ignored)
}

func (s *server) correct(user user, kind string, from, to object) {
	s.t.Helper()
	s.want(201, s.json(http.MethodPost, "/v1/me/corrections", user.token, object{"kind": kind, "from": from, "to": to}))
}

type imported struct {
	ID         int64  `json:"id"`
	FinishedAt *int64 `json:"finished_at" femme:"required"`
	Total      int64  `json:"total"`
	Accepted   int64  `json:"accepted"`
	Duplicates int64  `json:"duplicates"`
	Ignored    int64  `json:"ignored"`
}

func (s *server) upload(token, file string) response {
	s.t.Helper()
	return s.request(http.MethodPost, "/v1/me/imports", file, "Authorization: Bearer "+token)
}

// storeAll does what the worker does until nothing is left.
func (s *server) storeAll() {
	s.t.Helper()
	for more := true; more; {
		var err error
		if more, err = imports.StoreNext(s.t.Context(), s.App.App); err != nil {
			s.t.Fatal(err)
		}
	}
}

// importFile uploads a file, lets the worker store it, and returns the result.
func (s *server) importFile(user user, file string) imported {
	s.t.Helper()
	id := parse[imported](s.t, s.want(202, s.upload(user.token, file))).ID
	s.storeAll()
	result := read[imported](s, fmt.Sprintf("/v1/me/imports/%d", id), user.token)
	equal(s.t, true, result.FinishedAt != nil)
	equal(s.t, result.Total, result.Accepted+result.Duplicates+result.Ignored)
	return result
}

func TestOnePlayCanBeGivenOtherNames(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("ada"), s.user("ben")
	s.play(user,
		object{"artist": "Radiohed", "title": "Crep", "album": "Pablo Honey", "listened_at": 1_700_000_000},
		object{"artist": "Radiohed", "title": "Crep", "album": "Pablo Honey", "listened_at": 1_700_001_000},
		object{"artist": "Radiohead", "title": "Creep", "listened_at": 1_700_001_000})
	s.want(204, s.json(http.MethodPatch, "/v1/scrobbles/1", user.token, object{"artist": "Radiohead", "title": "Creep"}))
	oldest := s.history(user)[2]
	equal(t, "Radiohead", oldest.Artist.Name)
	equal(t, "Creep", oldest.Track.Title)
	// The album was by the artist, so it follows.
	equal(t, "Pablo Honey", oldest.Album.Title)
	s.Expect(1, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id where a.name = 'Radiohead'")
	s.Expect(1, "select count(*) from scrobbles s join tracks t on t.id = s.track_id where t.title = 'Crep'")

	s.want(204, s.json(http.MethodPatch, "/v1/scrobbles/1", user.token, object{"album": ""}))
	equal(t, nil, s.history(user)[2].Album)

	// Play 2 would become play 3.
	s.want(409, s.json(http.MethodPatch, "/v1/scrobbles/2", user.token, object{"artist": "Radiohead", "title": "Creep"}))
	equal(t, 3, len(s.history(user)))
	s.want(400, s.json(http.MethodPatch, "/v1/scrobbles/1", user.token, object{"title": " "}))
	s.want(400, s.json(http.MethodPatch, "/v1/scrobbles/1", user.token, object{"listened_at": 5}))
	s.want(404, s.json(http.MethodPatch, "/v1/scrobbles/1", other.token, object{"title": "X"}))
	s.want(403, s.json(http.MethodPatch, "/v1/scrobbles/1", s.newToken(user.id, auth.TokenAPI), object{"title": "X"}))
}

func TestPlaysAreDeletedByEveryFilterGivenAndNeverByAMistypedOne(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("cam"), s.user("dee")
	plays := []object{
		{"artist": "A", "title": "One", "album": "X", "listened_at": 1_700_000_000},
		{"artist": "A", "title": "One", "listened_at": 1_700_001_000},
		{"artist": "A", "title": "Two", "listened_at": 1_700_002_000},
		{"artist": "B", "title": "Three", "listened_at": 1_700_003_000},
		{"artist": "B", "title": "Three", "listened_at": 1_700_004_000},
	}
	s.play(user, plays...)
	s.play(other, plays...)
	many := "?from=0" + strings.Repeat("&from=0", 32) + "&artist=99"
	for _, query := range []string{"", "?", "?artist=1&form=0", "?artist=x", "?artist=", "?ids=1,x", "?ids=1_0", "?source=spotify", "?to=1&to=1800000000", many} {
		s.want(400, s.json(http.MethodDelete, "/v1/scrobbles"+query, user.token, nil))
	}
	equal(t, 5, len(s.history(user)))

	for _, c := range []struct {
		filter  string
		deleted int64
	}{
		// The end of the range is not part of it.
		{"track=1&from=1700000000&to=1700001000", 1},
		{"album=1", 0},
		{"source=lastfm", 0},
		{"ids=4,6", 1}, // 6 is someone else's
		{"artist=1&source=native", 2},
		{"from=0", 1},
	} {
		equal(t, c.deleted, parse[struct {
			Deleted int64 `json:"deleted"`
		}](t, s.json(http.MethodDelete, "/v1/scrobbles?"+c.filter, user.token, nil)).Deleted)
	}
	equal(t, 0, len(s.history(user)))
	equal(t, 5, len(s.history(other)))
	s.want(403, s.json(http.MethodDelete, "/v1/scrobbles?from=0", s.newToken(other.id, auth.TokenAPI), nil))
}

func TestACorrectedArtistIsRightInThePastInNewPlaysAndForThisUserOnly(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("eva"), s.user("fay")
	wrong := object{"artist": "Bjork", "title": "Joga", "album": "Homogenic", "listened_at": 1_700_000_000}
	s.play(user, wrong,
		object{"artist": "Björk", "title": "Joga", "listened_at": 1_700_000_000},
		object{"artist": "Bjork", "title": "Hunter", "listened_at": 1_700_001_000})
	s.play(other, wrong)
	// Track 1 is Joga by Bjork.
	s.want(204, s.json(http.MethodPut, "/v1/me/loves/tracks/1", user.token, nil))
	s.want(204, s.json(http.MethodPut, "/v1/me/loves/artists/1", user.token, nil))
	s.want(204, s.request(http.MethodPut, "/v1/me/covers/1", "\x89PNG\r\n\x1a\n-pixels", "Authorization: Bearer "+user.token))

	s.correct(user, "artists", object{"artist": "bjork"}, object{"artist": "Björk"})
	// The play that existed under both names counts once.
	plays := s.history(user)
	equal(t, 2, len(plays))
	for _, play := range plays {
		equal(t, "Björk", play.Artist.Name)
	}
	equal(t, true, plays[1].Track.Loved)
	equal(t, true, plays[1].Cover != nil)
	s.Expect(1, "select count(*) from loves l join artists a on a.id = l.item_id where l.kind = 'artists' and a.name = 'Björk'")
	equal(t, "Bjork", s.history(other)[0].Artist.Name)

	// Every protocol, a repeated play, now playing, loves and covers follow.
	s.play(user, object{"artist": "Bjork", "title": "Hunter", "listened_at": 1_700_001_000})
	equal(t, 2, len(s.history(user)))
	s.want(200, s.request(http.MethodPost, "/1/submit-listens",
		`{"listen_type":"single","payload":[{"listened_at":1700002000,"track_metadata":{"artist_name":"BJORK","track_name":"Bachelorette","release_name":"Homogenic"}}]}`,
		"Authorization: Token "+s.newToken(user.id, auth.TokenAPI)))
	equal(t, "Björk", s.history(user)[0].Artist.Name)
	s.Expect(1, "select count(*) from scrobbles s join albums al on al.id = s.album_id join artists a on a.id = al.artist_id join tracks t on t.id = s.track_id where t.title = 'Bachelorette' and a.name = 'Björk'")
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", user.token, object{"artist": "Bjork", "title": "Pluto"}))
	s.Expect(1, "select count(*) from now_playing n join tracks t on t.id = n.track_id join artists a on a.id = t.artist_id where a.name = 'Björk'")
	s.want(200, s.request(http.MethodPost, "/2.0/", "api_key=any&format=json&sk="+s.newToken(user.id, auth.TokenLastfm)+"&method=track.love&artist=Bjork&track=Hunter",
		"Content-Type: application/x-www-form-urlencoded"))
	equal(t, true, s.history(user)[1].Track.Loved)
}

func TestACorrectedTrackOrAlbumLeavesTheRestAloneAndCorrectionsNeverChain(t *testing.T) {
	s := start(t, nil)
	user := s.user("gia")
	s.play(user,
		object{"artist": "A", "title": "Song (Remastered)", "album": "LP (Deluxe)", "listened_at": 1_700_000_000},
		object{"artist": "A", "title": "Other", "album": "LP (Deluxe)", "listened_at": 1_700_001_000})
	s.correct(user, "tracks", object{"artist": "A", "title": "Song (Remastered)"}, object{"artist": "A", "title": "Song"})
	s.correct(user, "albums", object{"artist": "A", "title": "LP (Deluxe)"}, object{"artist": "A", "title": "LP"})
	plays := s.history(user)
	equal(t, "Other", plays[0].Track.Title)
	equal(t, "Song", plays[1].Track.Title)
	for _, play := range plays {
		equal(t, "LP", play.Album.Title)
	}

	// The artist changes later. What the player sends is still matched under its old names.
	s.correct(user, "artists", object{"artist": "A"}, object{"artist": "AA"})
	s.play(user, object{"artist": "A", "title": "Song (Remastered)", "album": "LP (Deluxe)", "listened_at": 1_700_002_000})
	latest := s.history(user)[0]
	equal(t, "AA", latest.Artist.Name)
	equal(t, "Song", latest.Track.Title)
	equal(t, "LP", latest.Album.Title)
	s.Expect(1, "select count(distinct track_id) from scrobbles s join tracks t on t.id = s.track_id where t.title = 'Song'")
	s.Expect(1, "select count(distinct album_id) from scrobbles")

	// Going back replaces the first correction instead of fighting it.
	s.correct(user, "artists", object{"artist": "AA"}, object{"artist": "A"})
	s.play(user, object{"artist": "A", "title": "X", "listened_at": 1_700_003_000}, object{"artist": "AA", "title": "X", "listened_at": 1_700_004_000})
	for _, play := range s.history(user) {
		equal(t, "A", play.Artist.Name)
	}

	type name struct {
		Artist string `json:"artist"`
		Title  string `json:"title"`
	}
	list := read[struct {
		Corrections []struct {
			ID   int64  `json:"id"`
			Kind string `json:"kind"`
			From name   `json:"from"`
			To   name   `json:"to"`
		} `json:"corrections"`
	}](s, "/v1/me/corrections", user.token).Corrections
	equal(t, 3, len(list))
	equal(t, "AA", list[2].From.Artist)
	path := fmt.Sprintf("/v1/me/corrections/%d", list[2].ID)
	s.want(404, s.json(http.MethodDelete, path, s.user("hal").token, nil))
	s.want(204, s.json(http.MethodDelete, path, user.token, nil))
	s.play(user, object{"artist": "AA", "title": "Y", "listened_at": 1_700_005_000})
	equal(t, "AA", s.history(user)[0].Artist.Name)

	for _, bad := range []struct{ kind, from, to, title string }{{"artists", "A", " a ", ""}, {"tracks", "A", "B", ""}, {"artists", "A", "B", "T"}, {"genres", "A", "B", ""}} {
		s.want(400, s.json(http.MethodPost, "/v1/me/corrections", user.token, object{
			"kind": bad.kind, "from": object{"artist": bad.from, "title": bad.title}, "to": object{"artist": bad.to, "title": bad.title},
		}))
	}
}

func TestPastAndNewPlaysEndUpUnderTheSameNamesWhateverTheOrderOfCorrections(t *testing.T) {
	s := start(t, nil)
	type rule struct{ kind, artist, title, toArtist, toTitle string }
	artist := rule{"artists", "A", "", "B", ""}
	for i, rules := range [][]rule{
		// The right artist's own rules count for plays that arrive under the wrong one.
		{{"tracks", "B", "t", "B", "Right"}, {"albums", "B", "lp", "B", "Right LP"}, artist},
		// Rules made for the wrong artist go along.
		{{"tracks", "A", "t", "A", "Right"}, {"albums", "A", "lp", "A", "Right LP"}, artist},
		// A rule may still use the name that was replaced before, on either side.
		{artist, {"tracks", "A", "t", "A", "Right"}, {"albums", "A", "lp", "B", "Right LP"}},
	} {
		user := s.user(fmt.Sprintf("user%d", i))
		s.play(user,
			object{"artist": "A", "title": "t", "album": "lp", "listened_at": 1_700_000_000},
			object{"artist": "B", "title": "t", "album": "lp", "listened_at": 1_700_001_000})
		for _, r := range rules {
			s.correct(user, r.kind, object{"artist": r.artist, "title": r.title}, object{"artist": r.toArtist, "title": r.toTitle})
		}
		for n, sent := range []string{"A", "B"} {
			s.play(user, object{"artist": sent, "title": "t", "album": "lp", "listened_at": 1_700_002_000 + n*1000})
			for _, play := range s.history(user) {
				equal(t, "B", play.Artist.Name)
				equal(t, "Right", play.Track.Title)
				equal(t, "Right LP", play.Album.Title)
			}
		}
		equal(t, 4, len(s.history(user)))
	}
	// Either order of two corrections in a row leads to the last name.
	for i, rules := range [][2][2]string{{{"X", "Y"}, {"Y", "Z"}}, {{"Y", "Z"}, {"X", "Y"}}} {
		user := s.user(fmt.Sprintf("chain%d", i))
		s.play(user, object{"artist": "X", "title": "t", "listened_at": 1_700_000_000}, object{"artist": "Y", "title": "t", "listened_at": 1_700_001_000})
		for _, r := range rules {
			s.correct(user, "artists", object{"artist": r[0]}, object{"artist": r[1]})
		}
		s.play(user, object{"artist": "X", "title": "t", "listened_at": 1_700_002_000}, object{"artist": "Y", "title": "t", "listened_at": 1_700_003_000})
		for _, play := range s.history(user) {
			equal(t, "Z", play.Artist.Name)
		}
	}
	// Two rules that meet in a circle once their artists are one cancel out.
	user := s.user("circle")
	s.correct(user, "tracks", object{"artist": "A", "title": "x"}, object{"artist": "A", "title": "y"})
	s.correct(user, "tracks", object{"artist": "B", "title": "y"}, object{"artist": "B", "title": "x"})
	s.correct(user, "artists", object{"artist": "A"}, object{"artist": "B"})
	s.Expect(1, "select count(*) from corrections c join users u on u.id = c.user_id where username = 'circle'")
}

// That the play is named again is tested in internal/corrections. This is what the API answers.
func TestAPlaySentWhileACorrectionIsDeletedIsNamedAgain(t *testing.T) {
	s := start(t, nil)
	user := s.user("rio")
	s.correct(user, "artists", object{"artist": "Old"}, object{"artist": "New"})
	path := fmt.Sprintf("/v1/me/corrections/%d", s.Count("select id from corrections"))
	s.want(404, s.json(http.MethodDelete, path, s.user("sue").token, nil))
	s.want(204, s.json(http.MethodDelete, path, user.token, nil))
	s.want(404, s.json(http.MethodDelete, path, user.token, nil))
}

func TestLovesAndCoversFollowCorrectionsMadeBeforeThemByNameAndByAnOldID(t *testing.T) {
	s := start(t, nil)
	user := s.user("sol")
	s.play(user, object{"artist": "Old", "title": "T", "album": "LP", "listened_at": 1_700_000_000})
	s.correct(user, "artists", object{"artist": "Old"}, object{"artist": "New"})
	const names = `select count(*) from loves l left join tracks t on l.kind = 'tracks' and t.id = l.item_id left join albums al on l.kind = 'albums' and al.id = l.item_id
		join artists a on a.id = coalesce(t.artist_id, al.artist_id, l.item_id) where a.name = 'New'`

	result := s.importFile(user, `{"type":"love","kind":"tracks","artist":"Old","title":"T"}
{"type":"love","kind":"albums","artist":"Old","title":"LP"}
{"type":"love","kind":"artists","artist":"Old"}`)
	equal(t, 3, result.Accepted)
	s.Expect(3, names)

	s.Exec("delete from loves")

	// Id 1 is the old name of each. A client may have kept it.
	for _, kind := range []string{"tracks", "albums", "artists"} {
		path := "/v1/me/loves/" + kind + "/1"
		s.want(204, s.json(http.MethodDelete, path, user.token, nil))
		s.Expect(0, "select count(*) from loves")
		s.want(204, s.json(http.MethodPut, path, user.token, nil))
		s.Expect(1, names)
		s.want(204, s.json(http.MethodDelete, path, user.token, nil))
	}
	s.want(204, s.request(http.MethodPut, "/v1/me/covers/1", "\x89PNG\r\n\x1a\n", "Authorization: Bearer "+user.token))
	equal(t, true, s.history(user)[0].Cover != nil)
	s.want(204, s.json(http.MethodDelete, "/v1/me/covers/1", user.token, nil))
	equal(t, nil, s.history(user)[0].Cover)
}

func TestAnExportBringsEverythingToAnotherAccount(t *testing.T) {
	s := start(t, nil)
	user := s.user("ivy")
	// More than one page of the export, with equal times across the page border.
	for batch := range 5 {
		items := make([]object, 1000)
		for i := range items {
			title := "Even\u2028"
			if i%2 == 1 {
				title = "Odd"
			}
			items[i] = object{"artist": `Ä "quoted" \ artist`, "title": title, "album": "LP", "album_artist": "Various", "listened_at": 1_700_000_000 + batch*1000 + i/2, "duration_ms": 200_000}
		}
		s.play(user, items...)
	}
	s.Exec("update scrobbles set client = 'player' where id = 1")
	for _, item := range []string{"artists/1", "albums/1", "tracks/1"} {
		s.want(204, s.json(http.MethodPut, "/v1/me/loves/"+item, user.token, nil))
	}
	s.Exec("update loves set loved_at = to_timestamp(1600000000)")
	s.correct(user, "tracks", object{"artist": "A", "title": "Wrong"}, object{"artist": "A", "title": "Right"})
	// Long enough for encode to break its line.
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("-pixels", 12)
	s.want(204, s.request(http.MethodPut, "/v1/me/covers/1", png, "Authorization: Bearer "+user.token))

	exported := s.want(200, s.json(http.MethodGet, "/v1/me/export", user.token, nil))
	equal(t, "application/x-ndjson", exported.header("Content-Type"))
	equal(t, `attachment; filename="femme-ivy.jsonl"`, exported.header("Content-Disposition"))
	equal(t, 1+5000+3+1+1, strings.Count(exported.body, "\n"))

	other := s.user("jon")
	result := s.importFile(other, exported.body)
	equal(t, 5005, result.Accepted)
	equal(t, 0, result.Ignored)
	// Every column but the source is the same.
	const columns = "select s.track_id, s.album_id, s.listened_at, s.duration_ms, s.played_ms, s.client from scrobbles s where s.user_id = "
	s.Expect(0, "select count(*) from ("+columns+"1 except "+columns+"2) d")
	s.Expect(5000, "select count(*) from scrobbles where user_id = 2 and source = 'import'")
	s.Expect(3, "select count(*) from loves where user_id = 2 and loved_at = to_timestamp(1600000000)")
	s.Expect(1, "select count(*) from covers a join covers b on a.image = b.image and a.track_id = b.track_id where a.user_id = 1 and b.user_id = 2")
	s.play(other, object{"artist": "A", "title": "Wrong", "listened_at": 1_700_000_000})
	s.Expect(1, "select count(*) from scrobbles s join tracks t on t.id = s.track_id where user_id = 2 and t.title = 'Right'")
	// Only the loves, the correction and the cover count again.
	again := s.importFile(other, exported.body)
	equal(t, 5000, again.Duplicates)
	s.Expect(5001, "select count(*) from scrobbles where user_id = 2")

	s.want(401, s.json(http.MethodGet, "/v1/me/export", "", nil))
	s.want(403, s.json(http.MethodGet, "/v1/me/export", s.newToken(user.id, auth.TokenAPI), nil))
}

// The files of each service are read in internal/imports. These three show their plays over HTTP.

func TestListenBrainzAndSpotifyFilesAreReadWithoutCountingAPlayTwice(t *testing.T) {
	s := start(t, nil)
	user := s.user("kay")
	// Stored by a player already, two seconds off what Spotify says.
	s.play(user, object{"artist": "Phoebe Bridgers", "title": "Motion Sickness", "listened_at": 1_727_935_741})
	spotify := s.importFile(user, `[
 {"ts":"2024-10-03T06:12:48Z","ms_played":229813,"master_metadata_track_name":"Motion Sickness","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Stranger in the Alps"},
 {"ts":"2024-10-03T06:17:48Z","ms_played":180000,"master_metadata_track_name":"Kyoto","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher"},
 {"ts":"2024-10-03T06:18:00Z","ms_played":5120,"master_metadata_track_name":"Skipped","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher"}
]`)
	equal(t, 1, spotify.Accepted)
	equal(t, 1, spotify.Duplicates)
	equal(t, 1, spotify.Ignored)
	kyoto := s.history(user)[0]
	equal(t, "Kyoto", kyoto.Track.Title)
	equal(t, "import", kyoto.Source)
	// The start: 06:17:48 less three minutes.
	equal(t, 1_727_936_088, kyoto.ListenedAt)
}

func TestFilesOfTheExportToolsForLastfmAreReadAndLovedTracksNeverBecomePlays(t *testing.T) {
	s := start(t, nil)
	user := s.user("quinn")
	const header = "uts,utc_time,artist,artist_mbid,album,album_mbid,track,track_mbid\r\n"
	csv := s.importFile(user, header+`"1213032000","09 Jun 2008, 17:20","Godspeed, You","","The ""Best""`+"\n"+`Of","","Say ""Hi""",""`+"\r\n")
	equal(t, 1, csv.Accepted)
	quoted := s.history(user)[0]
	equal(t, "Godspeed, You", quoted.Artist.Name)
	equal(t, `Say "Hi"`, quoted.Track.Title)
	equal(t, 1_213_032_000, quoted.ListenedAt)
	equal(t, "import", quoted.Source)

	s.want(400, s.upload(user.token, header+`"1213031760","09 Jun 2008, 17:16","Björk","","","","Hunter",""`+"\r\n"))
	loved := s.importFile(user, `[{"track":[{"artist":{"url":"","name":"Björk","mbid":""},"date":{"uts":"1213031760","#text":""},"mbid":"","url":"","name":"Hunter"}],"@attr":{"user":"q"}}]`)
	equal(t, 1, loved.Accepted)
	equal(t, 1, len(s.history(user)))
}

func TestAppleMusicsDaysBecomePlaysInTheirHoursTheSameOnesFromANewerFile(t *testing.T) {
	s := start(t, nil)
	user := s.user("junior")
	const file = "Country,Track Identifier,Media type,Date Played,Hours,Play Duration Milliseconds,End Reason Type,Source Type,Play Count,Skip Count,Ignore For Recommendations,Track Reference,Track Description\n" +
		"Mexico,1670252659,AUDIO,20230417,\"11, 12, 17\",561678,NATURAL_END_OF_TRACK,IPHONE,3,0,false,1670252659,\"Junior H & Peso Pluma - El Azul\"\n"
	equal(t, 3, s.importFile(user, file).Accepted)
	plays := s.history(user)
	equal(t, 3, len(plays))
	for i, hour := range []int64{17, 12, 11} {
		equal(t, "Junior H & Peso Pluma", plays[i].Artist.Name)
		equal(t, "El Azul", plays[i].Track.Title)
		// 1681689600 is 2023-04-17 at midnight, UTC.
		equal(t, 1_681_689_600/3600+hour, plays[i].ListenedAt/3600)
	}
	equal(t, 3, s.importFile(user, file).Duplicates)
}

func TestAFileWithTooManyEntriesIsRefusedAsSuchInEveryFormat(t *testing.T) {
	s := start(t, nil)
	user := s.user("rae")
	for _, format := range [][3]string{
		{"", "1700000000,,a,,b,,c,\n", ""},
		{"", "a,b,c,\"10 Jun 2008, 08:00\"\n", ""},
		{"", `{"artist":"a","title":"b","listened_at":1700000000}` + "\n", ""},
		{"[", `{"artist":"a","title":"b","listened_at":1700000000},`, "{}]"},
	} {
		refused := s.want(413, s.upload(user.token, format[0]+strings.Repeat(format[1], 500_001)+format[2]))
		contains(t, refused.body, "500,000 entries")
	}
	s.Expect(0, "select count(*) from imports")
}

func TestACoverMayComeBeforeItsPlay(t *testing.T) {
	s := start(t, nil)
	user := s.user("pam")
	equal(t, 1, s.importFile(user, `{"type":"cover","artist":"A","title":"T","image":"iVBORw0KGgo="}`).Accepted)
	s.play(user, object{"artist": "A", "title": "T", "listened_at": 1_700_000_000})
	equal(t, true, s.history(user)[0].Cover != nil)
}

func TestUploadsHaveLimitsBelongToTheirUserAndCanBeStopped(t *testing.T) {
	s := start(t, nil)
	user, other := s.user("lou"), s.user("mia")
	const line = `{"artist":"A","title":"T","listened_at":1700000000}` + "\n"
	for _, bad := range []string{"", "hello", "[]", "[1]", "{}", `[{"artist":"A"}]`, "[" + line} {
		s.want(400, s.upload(user.token, bad))
	}
	s.want(401, s.request(http.MethodPost, "/v1/me/imports", line))
	s.want(403, s.upload(s.newToken(user.id, auth.TokenAPI), line))

	// Larger than any other route takes, and larger than this one does.
	large := line + strings.Repeat(" ", imports.MaxFile+1-len(line))
	equal(t, 1, s.importFile(user, large[:3*1024*1024]).Accepted)
	s.want(413, s.upload(user.token, large))
	// Every other route refuses at once, so the client may not get to send all of it.
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPut, s.base+"/v1/me/covers/1", strings.NewReader(large[:3*1024*1024]))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+user.token)
	if refused, err := client.Do(r); err == nil {
		_ = refused.Body.Close()
		equal(t, 413, refused.StatusCode)
	}
	s.Expect(0, "select count(*) from covers")

	var last imported
	for range s.Values().ImportsWaiting {
		last = parse[imported](t, s.upload(user.token, line))
	}
	equal(t, nil, last.FinishedAt)
	s.want(429, s.upload(user.token, line))
	path := fmt.Sprintf("/v1/me/imports/%d", last.ID)
	s.want(404, s.json(http.MethodGet, path, other.token, nil))
	s.want(404, s.json(http.MethodDelete, path, other.token, nil))
	s.want(204, s.json(http.MethodDelete, path, user.token, nil))
	s.want(202, s.upload(user.token, line))
	s.Expect(5, "select count(*) from import_parts")
}

func TestAPartThatCannotBeStoredIsGivenUpAndTheRestGoesOn(t *testing.T) {
	s := start(t, nil)
	user := s.user("nia")
	s.Exec("alter table scrobbles add check (duration_ms <> 666)")
	var file strings.Builder
	for i := range 501 {
		duration := 1000
		if i == 0 {
			duration = 666
		}
		fmt.Fprintf(&file, `{"artist":"A","title":"T","listened_at":%d,"duration_ms":%d}`+"\n", 1_700_000_000+i, duration)
	}
	s.want(202, s.upload(user.token, file.String()))
	for range 10 {
		s.storeAll()
		s.Exec("update import_parts set due_at = now()")
	}
	result := read[imported](s, "/v1/me/imports/1", user.token)
	equal(t, true, result.FinishedAt != nil)
	equal(t, 1, result.Accepted)
	equal(t, 500, result.Ignored)
}
