package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/redirects"
	"github.com/fmtracker/femme/internal/scrobbles"
)

type namedItem struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type titled struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
}

type member struct {
	Username string `json:"username"`
}

type memberPage struct {
	Items []member `json:"items"`
	Next  *int64   `json:"next" femme:"required"`
}

type playlist struct {
	Title       string   `json:"title"`
	Description *string  `json:"description" femme:"required"`
	IsPrivate   bool     `json:"is_private"`
	Owner       member   `json:"owner"`
	Members     []member `json:"members"`
	YourRole    *string  `json:"your_role" femme:"required"`
	Invite      *string  `json:"invite" femme:"required"`
	Tracks      []struct {
		ID      int64     `json:"id"`
		Title   string    `json:"title"`
		Artist  namedItem `json:"artist"`
		AddedBy *member   `json:"added_by" femme:"required"`
	} `json:"tracks"`
}

type listedPlaylist struct {
	ID      int64   `json:"id"`
	Title   string  `json:"title"`
	Tracks  int64   `json:"tracks"`
	Artists []int64 `json:"artists"`
	Has     *bool   `json:"has" femme:"required"`
}

func follow(s *server, who user, whom string) response {
	s.t.Helper()
	return s.json(http.MethodPut, "/v1/me/following/"+whom, who.token, nil)
}

func followList(s *server, name, side, token, query string) memberPage {
	s.t.Helper()
	return parse[memberPage](s.t, s.json(http.MethodGet, "/v1/users/"+name+"/"+side+query, token, nil))
}

func setPrivate(s *server, u user, private bool) {
	s.t.Helper()
	s.want(200, s.json(http.MethodPatch, "/v1/me", u.token, object{"is_private": private}))
}

func newTrack(s *server, artist, title string) int64 {
	s.t.Helper()
	id, err := catalog.ResolveItem(s.t.Context(), s.Queries(), catalog.Tracks, artist, title)
	if err != nil {
		s.t.Fatal(err)
	}
	return id
}

func newPlaylist(s *server, u user, title string, private bool) int64 {
	s.t.Helper()
	made := s.want(201, s.json(http.MethodPost, "/v1/me/playlists", u.token, object{"title": title, "is_private": private}))
	return parse[struct {
		ID int64 `json:"id"`
	}](s.t, made).ID
}

func playlistPath(id int64) string { return fmt.Sprintf("/v1/playlists/%d", id) }

func showPlaylist(s *server, id int64, token string) playlist {
	s.t.Helper()
	return parse[playlist](s.t, s.json(http.MethodGet, playlistPath(id), token, nil))
}

func onTrack(s *server, method string, id, track int64, token string, body any) response {
	s.t.Helper()
	return s.json(method, fmt.Sprintf("%s/tracks/%d", playlistPath(id), track), token, body)
}

func newInvite(s *server, id int64, owner user) string {
	s.t.Helper()
	return parse[struct {
		Invite string `json:"invite"`
	}](s.t, s.json(http.MethodPost, playlistPath(id)+"/invite", owner.token, nil)).Invite
}

func joinPlaylist(s *server, id int64, token, key string) response {
	s.t.Helper()
	return s.json(http.MethodPost, playlistPath(id)+"/members", token, object{"invite": key})
}

func listPlaylists(s *server, path, token string) []listedPlaylist {
	s.t.Helper()
	return parse[struct {
		Items []listedPlaylist `json:"items"`
	}](s.t, s.json(http.MethodGet, path, token, nil)).Items
}

// playlistTitles are the titles of the tracks in order, one after the other.
func playlistTitles(s *server, id int64) string {
	s.t.Helper()
	var titles strings.Builder
	for _, track := range showPlaylist(s, id, "").Tracks {
		titles.WriteString(track.Title)
	}
	return titles.String()
}

func TestFollowingIsOneWayOnceEachAndShowsInListsAndOnTheProfile(t *testing.T) {
	s := start(t, nil)
	ada, bob, eve := s.user("ada"), s.user("bob"), s.user("eve")
	s.want(204, follow(s, ada, "BOB"))
	s.want(204, follow(s, ada, "bob"))
	s.want(204, follow(s, eve, "bob"))
	s.want(400, follow(s, ada, "ada"))
	s.want(404, follow(s, ada, "nobody"))
	s.want(403, s.json(http.MethodPut, "/v1/me/following/bob", s.newToken(eve.id, auth.TokenAPI), nil))

	page := followList(s, "bob", "followers", "", "?limit=1")
	equal(t, 1, len(page.Items))
	equal(t, "eve", page.Items[0].Username)
	rest := followList(s, "bob", "followers", "", fmt.Sprintf("?limit=1&before=%d", *page.Next))
	equal(t, "ada", rest.Items[0].Username)
	equal(t, nil, rest.Next)
	equal(t, "bob", followList(s, "ada", "following", "", "").Items[0].Username)
	equal(t, 0, len(followList(s, "bob", "following", "", "").Items))

	type you struct {
		Follows    bool `json:"follows"`
		FollowedBy bool `json:"followed_by"`
	}
	type profile struct {
		Followers int64 `json:"followers"`
		Following int64 `json:"following"`
		You       *you  `json:"you" femme:"required"`
	}
	seen := parse[profile](t, s.json(http.MethodGet, "/v1/users/bob", ada.token, nil))
	equal(t, 2, seen.Followers)
	equalPtr(t, you{Follows: true}, seen.You)
	back := parse[profile](t, s.json(http.MethodGet, "/v1/users/ada", bob.token, nil))
	equal(t, 1, back.Following)
	equalPtr(t, you{FollowedBy: true}, back.You)
	for _, token := range []string{"", bob.token} {
		equal(t, nil, parse[profile](t, s.json(http.MethodGet, "/v1/users/bob", token, nil)).You)
	}

	s.want(204, s.json(http.MethodDelete, "/v1/me/following/bob", ada.token, nil))
	equal(t, 1, len(followList(s, "bob", "followers", "", "").Items))
}

func TestAPrivateUserIsInNobodysListsCountsOrActivity(t *testing.T) {
	s := start(t, nil)
	ada, pia := s.user("ada"), s.user("pia")
	s.want(204, follow(s, ada, "pia"))
	s.want(204, follow(s, pia, "ada"))
	if _, err := scrobbles.Submit(t.Context(), s.App.App, pia.id, scrobbles.SourceNative, []catalog.Submission{{Artist: "Secret", Title: "Song", ListenedAt: 1_700_000_000}}); err != nil {
		t.Fatal(err)
	}
	setPrivate(s, pia, true)

	for _, token := range []string{"", ada.token} {
		for _, side := range []string{"followers", "following"} {
			equal(t, 0, len(followList(s, "ada", side, token, "").Items))
		}
	}
	equal(t, 1, len(followList(s, "ada", "followers", pia.token, "").Items))
	contains(t, s.json(http.MethodGet, "/v1/users/ada", ada.token, nil).body, `"followers":0,"following":0`)
	for _, path := range []string{"/v1/me/following/activity", "/v1/me/export"} {
		equal(t, false, strings.Contains(s.want(200, s.json(http.MethodGet, path, ada.token, nil)).body, "pia"))
	}
	s.want(404, follow(s, ada, "pia"))
	s.want(404, s.json(http.MethodGet, "/v1/users/pia/followers", ada.token, nil))
	// The same answer with and without such a user.
	for _, name := range []string{"nobody", "pia"} {
		s.want(204, s.json(http.MethodDelete, "/v1/me/following/"+name, ada.token, nil))
	}
	setPrivate(s, pia, false)
	equal(t, 0, len(followList(s, "ada", "following", "", "").Items))
}

func TestActivityHasWhoPlaysNowFirstThenTheLatestPlay(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	for _, one := range []struct {
		name string
		at   int64
	}{{"quiet", 0}, {"early", 1_700_000_000}, {"late", 1_700_500_000}, {"live", 1_600_000_000}, {"stranger", 1_700_500_000}} {
		user := s.user(one.name)
		if one.name != "stranger" {
			s.want(204, follow(s, ada, one.name))
		}
		if one.name != "quiet" {
			item := catalog.Submission{Artist: "A", Title: one.name, Album: new("Al"), ListenedAt: one.at}
			if _, err := scrobbles.Submit(t.Context(), s.App.App, user.id, scrobbles.SourceNative, []catalog.Submission{item}); err != nil {
				t.Fatal(err)
			}
		}
		if one.name == "live" {
			if err := scrobbles.SetNowPlaying(t.Context(), s.App.App, user.id, catalog.Submission{Artist: "B", Title: "Now"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	items := parse[struct {
		Items []struct {
			Username   string `json:"username"`
			NowPlaying *struct {
				Track titled `json:"track"`
			} `json:"now_playing" femme:"required"`
			LastPlay *struct {
				Track      titled  `json:"track"`
				Album      *titled `json:"album" femme:"required"`
				ListenedAt int64   `json:"listened_at"`
			} `json:"last_play" femme:"required"`
		} `json:"items"`
	}](t, s.json(http.MethodGet, "/v1/me/following/activity", ada.token, nil)).Items
	equal(t, 4, len(items))
	for i, name := range []string{"live", "late", "early", "quiet"} {
		equal(t, name, items[i].Username)
	}
	equal(t, "Now", items[0].NowPlaying.Track.Title)
	equal(t, nil, items[1].NowPlaying)
	equal(t, "Al", items[1].LastPlay.Album.Title)
	equal(t, 1_700_000_000, items[2].LastPlay.ListenedAt)
	equal(t, nil, items[3].LastPlay)
	s.want(401, s.json(http.MethodGet, "/v1/me/following/activity", "", nil))
}

func TestAPlaylistIsMadeFilledPutInOrderChangedAndDeleted(t *testing.T) {
	s := start(t, nil)
	ada, eve := s.user("ada"), s.user("eve")
	id := newPlaylist(s, ada, "  Night drive ", false)
	var tracks [4]int64
	for i, title := range []string{"a", "b", "c", "d"} {
		tracks[i] = newTrack(s, "Artist", title)
		s.want(204, onTrack(s, http.MethodPut, id, tracks[i], ada.token, nil))
	}
	s.want(204, onTrack(s, http.MethodPut, id, tracks[0], ada.token, nil))
	equal(t, "abcd", playlistTitles(s, id))
	for _, move := range []struct {
		track, position int
		want            string
	}{{3, 1, "dabc"}, {3, 3, "abdc"}, {0, 99, "bdca"}, {2, 3, "bdca"}} {
		s.want(204, onTrack(s, http.MethodPatch, id, tracks[move.track], ada.token, object{"position": move.position}))
		equal(t, move.want, playlistTitles(s, id))
	}
	s.want(204, onTrack(s, http.MethodDelete, id, tracks[3], ada.token, nil))
	s.want(404, onTrack(s, http.MethodDelete, id, tracks[3], ada.token, nil))
	s.want(404, onTrack(s, http.MethodPatch, id, tracks[3], ada.token, object{"position": 1}))
	s.want(400, onTrack(s, http.MethodPatch, id, tracks[0], ada.token, object{"position": 0}))
	s.want(404, onTrack(s, http.MethodPut, id, 999_999, ada.token, nil))
	s.want(204, onTrack(s, http.MethodPatch, id, tracks[0], ada.token, object{"position": 2}))
	equal(t, "bac", playlistTitles(s, id))

	// Nobody else changes it.
	path := playlistPath(id)
	s.want(401, onTrack(s, http.MethodPut, id, tracks[3], "", nil))
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		s.want(403, onTrack(s, method, id, tracks[0], eve.token, nil))
	}
	s.want(403, s.json(http.MethodPatch, path, eve.token, object{"title": "Mine"}))
	s.want(403, s.json(http.MethodDelete, path, eve.token, nil))
	s.want(403, s.json(http.MethodPost, path+"/invite", eve.token, nil))

	s.want(204, s.json(http.MethodPatch, path, ada.token, object{"description": "For the road\r\nhome"}))
	kept := showPlaylist(s, id, "")
	equal(t, "Night drive", kept.Title)
	equalPtr(t, "For the road\nhome", kept.Description)
	equalPtr(t, member{"ada"}, kept.Tracks[0].AddedBy)
	s.want(204, s.json(http.MethodPatch, path, ada.token, object{"title": "Day", "description": ""}))
	equal(t, nil, showPlaylist(s, id, "").Description)
	for _, bad := range []string{"", " ", "a\nb", "a\u202eb", strings.Repeat("x", 101)} {
		s.want(400, s.json(http.MethodPatch, path, ada.token, object{"title": bad}))
		s.want(400, s.json(http.MethodPost, "/v1/me/playlists", ada.token, object{"title": bad}))
	}
	s.want(400, s.json(http.MethodPatch, path, ada.token, object{"unknown": 1}))

	listed := listPlaylists(s, fmt.Sprintf("/v1/me/playlists?track=%d", tracks[3]), ada.token)
	equalPtr(t, false, listed[0].Has)
	equal(t, 3, listed[0].Tracks)
	equal(t, 1, len(listed[0].Artists))
	equal(t, nil, listPlaylists(s, "/v1/users/ada/playlists", "")[0].Has)

	s.want(204, s.json(http.MethodDelete, path, ada.token, nil))
	s.want(404, s.json(http.MethodGet, path, ada.token, nil))
	s.Expect(0, "select count(*) from playlist_tracks")
}

func TestAPlaylistIsChangedByWhoeverJoinedWithTheInvitationUntilTheyLeave(t *testing.T) {
	s := start(t, nil)
	ada, bob, eve := s.user("ada"), s.user("bob"), s.user("eve")
	id := newPlaylist(s, ada, "Ours", true)
	path := playlistPath(id)
	track := newTrack(s, "Artist", "Song")
	for _, token := range []string{"", bob.token} {
		s.want(404, s.json(http.MethodGet, path, token, nil))
	}
	s.want(404, onTrack(s, http.MethodPut, id, track, bob.token, nil))

	first := newInvite(s, id, ada)
	key := newInvite(s, id, ada)
	s.want(404, joinPlaylist(s, id, bob.token, first))
	s.want(404, joinPlaylist(s, id, bob.token, "nonsense\x00"))
	s.want(200, s.json(http.MethodGet, path+"?invite="+key, "", nil))
	s.want(404, s.json(http.MethodGet, path+"?invite="+first, "", nil))
	s.want(204, joinPlaylist(s, id, bob.token, key))
	s.want(204, joinPlaylist(s, id, bob.token, key))
	s.want(204, joinPlaylist(s, id, ada.token, key))

	s.want(204, onTrack(s, http.MethodPut, id, track, bob.token, nil))
	seen := showPlaylist(s, id, bob.token)
	equalPtr(t, "member", seen.YourRole)
	equal(t, nil, seen.Invite)
	equal(t, 1, len(seen.Members))
	equalPtr(t, member{"bob"}, seen.Tracks[0].AddedBy)
	equalPtr(t, key, showPlaylist(s, id, ada.token).Invite)
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		s.want(403, s.json(method, path, bob.token, object{"title": "Bob's"}))
	}
	equal(t, 1, len(listPlaylists(s, "/v1/me/playlists", bob.token)))
	// Its name is not told to those who may not see it.
	equal(t, 0, len(listPlaylists(s, "/v1/users/bob/playlists", eve.token)))

	// A public playlist can be seen without the invitation, but not joined.
	s.want(204, s.json(http.MethodDelete, path+"/invite", ada.token, nil))
	s.want(204, s.json(http.MethodPatch, path, ada.token, object{"is_private": false}))
	for _, old := range []string{key, "", "00000000000000000000000000000000"} {
		s.want(404, joinPlaylist(s, id, eve.token, old))
	}

	s.want(403, s.json(http.MethodDelete, path+"/members/bob", eve.token, nil))
	s.want(204, s.json(http.MethodDelete, path+"/members/BOB", bob.token, nil))
	s.want(403, onTrack(s, http.MethodDelete, id, track, bob.token, nil))
	s.want(404, s.json(http.MethodDelete, path+"/members/bob", ada.token, nil))
	equalPtr(t, member{"bob"}, showPlaylist(s, id, "").Tracks[0].AddedBy)
	s.Exec("delete from users where username = 'bob'")
	equal(t, nil, showPlaylist(s, id, "").Tracks[0].AddedBy)
}

func TestAPlaylistTellsNobodyAboutAPrivateUser(t *testing.T) {
	s := start(t, nil)
	ada, pia := s.user("ada"), s.user("pia")
	track, other := newTrack(s, "Artist", "Song"), newTrack(s, "Artist", "Other")
	shared := newPlaylist(s, ada, "Shared", false)
	key := newInvite(s, shared, ada)
	s.want(204, joinPlaylist(s, shared, pia.token, key))
	s.want(204, onTrack(s, http.MethodPut, shared, track, pia.token, nil))
	hers := newPlaylist(s, pia, "Hers", false)
	hersKey := newInvite(s, hers, pia)
	s.want(204, joinPlaylist(s, hers, ada.token, hersKey))
	setPrivate(s, pia, true)

	path := playlistPath(shared)
	for _, token := range []string{"", ada.token} {
		equal(t, false, strings.Contains(s.want(200, s.json(http.MethodGet, path, token, nil)).body, "pia"))
		s.want(404, s.json(http.MethodGet, playlistPath(hers)+"?invite="+hersKey, token, nil))
	}
	equal(t, 1, len(showPlaylist(s, shared, pia.token).Members))
	s.want(403, onTrack(s, http.MethodPut, shared, other, pia.token, nil))
	s.want(404, onTrack(s, http.MethodPut, hers, other, ada.token, nil))
	s.want(204, onTrack(s, http.MethodPut, hers, other, pia.token, nil))
	equal(t, 1, len(listPlaylists(s, "/v1/me/playlists", pia.token)))
	equal(t, 1, len(listPlaylists(s, "/v1/me/playlists", ada.token)))
	s.want(404, s.json(http.MethodDelete, path+"/members/pia", ada.token, nil))
	s.want(204, s.json(http.MethodDelete, path+"/members/pia", pia.token, nil))
	s.want(403, joinPlaylist(s, shared, pia.token, key))
}

func TestJoinedArtistsTakeTheirTracksAlongInPlaylistsEachOnce(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	const mbid = "fab34286-0000-4000-8000-000000000001"
	old := newTrack(s, "Ke$ha", "TiK ToK")
	between := newTrack(s, "Sasha", "Xpander")
	right := newTrack(s, "Kesha", "Tik Tok")
	blow := newTrack(s, "Ke$ha", "Blow")
	both := newPlaylist(s, ada, "Both", false)
	one := newPlaylist(s, ada, "One", false)
	for _, track := range []int64{old, between, right, blow} {
		s.want(204, onTrack(s, http.MethodPut, both, track, ada.token, nil))
	}
	s.want(204, onTrack(s, http.MethodPut, one, old, ada.token, nil))
	s.Exec("update artists set mbid = $1 where name in ('Ke$ha', 'Kesha')", mbid)
	conn, err := s.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = redirects.Join(t.Context(), conn, mbid, "Kesha", []string{"Ke$ha"})
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "Tik TokXpanderBlow", playlistTitles(s, both))
	equal(t, "Tik Tok", playlistTitles(s, one))
	for i, name := range []string{"Kesha", "Sasha", "Kesha"} {
		equal(t, name, showPlaylist(s, both, "").Tracks[i].Artist.Name)
	}
	// A user's own correction is not for everyone who has the playlist.
	s.want(201, s.json(http.MethodPost, "/v1/me/corrections", ada.token, object{"kind": "artists", "from": object{"artist": "Sasha"}, "to": object{"artist": "DJ Sasha"}}))
	equal(t, "Sasha", showPlaylist(s, both, ada.token).Tracks[1].Artist.Name)
}

func TestAnExportHasFollowsAndPlaylistsAndImportingItSkipsThem(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	s.user("bob")
	s.want(204, follow(s, ada, "bob"))
	id := newPlaylist(s, ada, "Mix", true)
	s.want(204, onTrack(s, http.MethodPut, id, newTrack(s, "Artist", "Song"), ada.token, nil))
	newPlaylist(s, ada, "Empty", false)
	exported := s.json(http.MethodGet, "/v1/me/export", ada.token, nil).body
	equal(t, 1+1+2, strings.Count(exported, "\n"))
	contains(t, exported, `"Song"`)
	file := exported + `{"artist":"A","title":"T","listened_at":1700000000}` + "\n"
	result := parse[struct {
		Total   int32 `json:"total"`
		Ignored int32 `json:"ignored"`
	}](t, s.request(http.MethodPost, "/v1/me/imports", file, "Authorization: Bearer "+ada.token))
	equal(t, 1, result.Total)
	equal(t, 0, result.Ignored)
}

func TestLimitsHoldForFollowsPlaylistsTracksAndMembers(t *testing.T) {
	s := start(t, nil)
	ada, bob := s.user("ada"), s.user("bob")
	id := newPlaylist(s, ada, "Full", false)
	key := newInvite(s, id, ada)
	track := newTrack(s, "Artist", "One more")
	s.Exec("insert into users (username, username_key, password_hash) select 'u' || n, 'u' || n, 'unused' from generate_series(1, 2000) n")
	s.Exec(`insert into follows (follower_id, followed_id) select $1::bigint, id from users where username ~ '^u\d'`, ada.id)
	s.Exec("insert into playlists (owner_id, title) select $1::bigint, 'p' from generate_series(1, 199)", ada.id)
	s.Exec(`insert into playlist_members (playlist_id, user_id) select $1::bigint, id from users where username ~ '^u\d' order by id limit 50`, id)
	s.Exec("insert into tracks (artist_id, title, title_key) select min(id), 't' || n, 't' || n from artists, generate_series(1, 1000) n group by n")
	s.Exec(`insert into playlist_tracks (playlist_id, track_id, position) select $1::bigint, id, id from tracks where title ~ '^t\d'`, id)
	s.want(409, follow(s, ada, "bob"))
	s.want(204, follow(s, ada, "u7"))
	s.want(409, s.json(http.MethodPost, "/v1/me/playlists", ada.token, object{"title": "One more"}))
	s.want(409, onTrack(s, http.MethodPut, id, track, ada.token, nil))
	s.want(409, joinPlaylist(s, id, bob.token, key))
	s.Exec("update rate_limits set count = 200 where bucket = 'follow:' || $1::bigint", ada.id)
	s.want(429, follow(s, ada, "u7"))
}

func TestAListShowsTheFirstFourArtistsOfAPlaylist(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	s.Exec("insert into artists (name, name_key) select 'a' || n, 'a' || n from generate_series(1, 6) n")
	s.Exec("insert into tracks (artist_id, title, title_key) select id, 't' || n, 't' || n from artists, generate_series(1, 2) n")
	s.Exec("insert into playlists (owner_id, title) values ($1, 'many'), ($1, 'one'), ($1, 'none')", ada.id)
	// Each artist twice, the last one first.
	s.Exec("insert into playlist_tracks (playlist_id, track_id, position) select 1, id, 10 - artist_id from tracks")
	s.Exec("insert into playlist_tracks (playlist_id, track_id, position) select 2, id, id from tracks where artist_id = 3")
	found := map[string][]int64{}
	for _, one := range listPlaylists(s, "/v1/users/ada/playlists", "") {
		found[one.Title] = one.Artists
	}
	equal(t, "map[many:[6 5 4 3] none:[] one:[3]]", fmt.Sprint(found))
}
