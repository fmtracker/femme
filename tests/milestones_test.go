package tests

import (
	"net/http"
	"testing"
)

func TestMilestonesAreTheRoundPlaysInTheOrderTheyWereHeard(t *testing.T) {
	s := start(t, nil)
	ada, bob := s.user("ada"), s.user("bob")
	type answer struct {
		Items []struct {
			Plays      int64 `json:"plays"`
			ListenedAt int64 `json:"listened_at"`
			Artist     struct {
				Name string `json:"name"`
			} `json:"artist"`
			Track struct {
				Title string `json:"title"`
			} `json:"track"`
			Album *struct {
				Title string `json:"title"`
			} `json:"album" femme:"required"`
		} `json:"items"`
		Next int64 `json:"next"`
	}
	get := func(token string) answer {
		t.Helper()
		return parse[answer](t, s.want(200, s.json(http.MethodGet, "/v1/users/ada/milestones", token, nil)))
	}
	none := get("")
	equal(t, 0, len(none.Items))
	equal(t, int64(1), none.Next)

	const first = 1_500_000_000
	playOnce(s, bob, "Other", "Other", "Other", first)
	playOnce(s, ada, "Burial", "Archangel", "Untrue", first+99*600)
	// Stored later, and heard before.
	s.Exec(`insert into scrobbles (user_id, track_id, source, listened_at)
		select u.id, (select track_id from scrobbles s where s.user_id = u.id), 'import', to_timestamp(1500000000 + n * 600) from users u, generate_series(0, 98) n where u.username = 'ada'`)
	reached := get("")
	equal(t, 2, len(reached.Items))
	equal(t, int64(500), reached.Next)
	hundredth := reached.Items[0]
	equal(t, int64(100), hundredth.Plays)
	equal(t, int64(first+99*600), hundredth.ListenedAt)
	equal(t, "Burial", hundredth.Artist.Name)
	equal(t, "Archangel", hundredth.Track.Title)
	equal(t, "Untrue", hundredth.Album.Title)
	equal(t, int64(1), reached.Items[1].Plays)
	equal(t, int64(first), reached.Items[1].ListenedAt)
	equal(t, true, reached.Items[1].Album == nil)

	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"is_private": true}))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada/milestones", bob.token, nil))
	equal(t, 2, len(get(ada.token).Items))

	s.Exec(`insert into scrobbles (user_id, track_id, source, listened_at)
		select s.user_id, s.track_id, 'import', to_timestamp(1400000000 + n)
		from (select s.* from scrobbles s join users u on u.id = s.user_id where u.username = 'ada' limit 1) s, generate_series(1, 49900) n`)
	last := get(ada.token)
	equal(t, 9, len(last.Items))
	equal(t, int64(100_000), last.Next)
	equal(t, int64(50_000), last.Items[0].Plays)
	equal(t, int64(first+99*600), last.Items[0].ListenedAt)
	equal(t, int64(25_000), last.Items[1].Plays)
	equal(t, int64(1_400_025_000), last.Items[1].ListenedAt)
}
