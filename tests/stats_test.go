package tests

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// Every expected number below is worked out by hand from the four plays in seedStats.

const (
	newYear = 1_767_225_600 // 2026-01-01T00:00:00Z
	day     = 86_400
)

// seedStats stores 2026-01-01 23:30 and 01-02 00:10 Björk Hyperballad; 01-02 12:00 Roads;
// 01-04 12:00 Glory Box (no duration).
func seedStats(s *server, userID int64) {
	s.t.Helper()
	s.submit(userID,
		catalog.Submission{Artist: "Björk", Title: "Hyperballad", Album: new("Post"), ListenedAt: newYear + 23*3600 + 1800, DurationMs: new(int32(321_000))},
		catalog.Submission{Artist: "Björk", Title: "Hyperballad", Album: new("Post"), ListenedAt: newYear + day + 600, DurationMs: new(int32(321_000))},
		catalog.Submission{Artist: "Portishead", Title: "Roads", Album: new("Dummy"), ListenedAt: newYear + day + 12*3600, DurationMs: new(int32(305_000))},
		catalog.Submission{Artist: "Portishead", Title: "Glory Box", Album: new("Dummy"), ListenedAt: newYear + 3*day + 12*3600})
}

type summary struct {
	Plays                int64  `json:"plays"`
	ListeningMs          int64  `json:"listening_ms"`
	UnknownDurationPlays int64  `json:"unknown_duration_plays"`
	Artists              int64  `json:"artists"`
	Albums               int64  `json:"albums"`
	Tracks               int64  `json:"tracks"`
	FirstAt              *int64 `json:"first_at" femme:"required"`
	LastAt               *int64 `json:"last_at" femme:"required"`
	LongestStreakDays    int64  `json:"longest_streak_days"`
	CurrentStreakDays    int64  `json:"current_streak_days"`
}

func TestSummaryAndProfileAddUpTheHandWorkedHistory(t *testing.T) {
	s := start(t, nil)
	user := s.user("fox")
	seedStats(s, user.id)

	got := read[summary](s, "/v1/users/fox/stats/summary", "")
	equal(t, 4, got.Plays)
	equal(t, 947_000, got.ListeningMs)
	equal(t, 1, got.UnknownDurationPlays)
	equal(t, 2, got.Artists)
	equal(t, 2, got.Albums)
	equal(t, 3, got.Tracks)
	equal(t, newYear+23*3600+1800, *got.FirstAt)
	equal(t, newYear+3*day+12*3600, *got.LastAt)
	equal(t, 2, got.LongestStreakDays)
	equal(t, 0, got.CurrentStreakDays)

	type profile struct {
		Username             string `json:"username"`
		Plays                int64  `json:"plays"`
		ListeningMs          int64  `json:"listening_ms"`
		UnknownDurationPlays int64  `json:"unknown_duration_plays"`
		NowPlaying           *struct {
			Track struct {
				Title string `json:"title"`
			} `json:"track"`
		} `json:"now_playing" femme:"required"`
		LastPlayed *struct {
			StartedAt int64 `json:"started_at"`
		} `json:"last_played" femme:"required"`
		FirstPlayAt *int64 `json:"first_play_at"`
	}
	fox := read[profile](s, "/v1/users/fox", "")
	equal(t, "fox", fox.Username)
	equal(t, 4, fox.Plays)
	equal(t, 947_000, fox.ListeningMs)
	equal(t, 1, fox.UnknownDurationPlays)
	equal(t, nil, fox.NowPlaying)

	if err := scrobbles.SetNowPlaying(t.Context(), s.App.App, user.id, catalog.Submission{Artist: "A", Title: "Playing"}); err != nil {
		t.Fatal(err)
	}
	equal(t, "Playing", read[profile](s, "/v1/users/fox", "").NowPlaying.Track.Title)
	s.Exec("update now_playing set expires_at = now() - interval '1 second'")
	equal(t, nil, read[profile](s, "/v1/users/fox", "").NowPlaying)

	equal(t, *got.LastAt, fox.LastPlayed.StartedAt)
	equal(t, *got.FirstAt, *fox.FirstPlayAt)
	s.Exec("update users set widget_hidden = true")
	equal(t, nil, read[profile](s, "/v1/users/fox", "").LastPlayed)
}

func TestWhetherAndSinceWhenSomeoneHasPlays(t *testing.T) {
	s := start(t, nil)
	owner, stranger := s.user("owl"), s.user("elk")
	type me struct {
		HasPlays bool `json:"has_plays" femme:"required"`
	}
	type profile struct {
		FirstPlayAt *int64 `json:"first_play_at"`
	}
	hasPlays := func(who user, want bool) {
		t.Helper()
		equal(t, want, read[me](s, "/v1/me", who.token).HasPlays)
	}
	hasPlays(owner, false)
	equal(t, nil, read[profile](s, "/v1/users/owl", owner.token).FirstPlayAt)

	seedStats(s, owner.id)
	hasPlays(owner, true)
	hasPlays(stranger, false)
	s.Exec("update users set is_private = true")
	equal(t, newYear+23*3600+1800, *read[profile](s, "/v1/users/owl", owner.token).FirstPlayAt)
	s.want(404, s.json(http.MethodGet, "/v1/users/owl", stranger.token, nil))
}

func TestAStreakCountsLocalDaysAlsoWhenTheClocksChange(t *testing.T) {
	s := start(t, nil)
	user := s.User("gnu")
	stockholm, err := time.LoadLocation("Europe/Stockholm")
	if err != nil {
		t.Fatal(err)
	}
	// In Stockholm the clocks went forward on 31 March 2024 and back on 27 October 2024.
	for _, at := range []string{
		"2024-03-30 00:10", "2024-03-30 23:50", "2024-03-31 23:50", "2024-04-01 00:10", "2024-04-03 12:00",
		"2024-10-25 23:59", "2024-10-26 00:00", "2024-10-26 23:59", "2024-10-27 23:59", "2024-10-28 00:00",
	} {
		local, err := time.ParseInLocation("2006-01-02 15:04", at, stockholm)
		if err != nil {
			t.Fatal(err)
		}
		s.submit(user, catalog.Submission{Artist: "A", Title: "T", ListenedAt: local.Unix()})
	}
	equal(t, 4, read[summary](s, "/v1/users/gnu/stats/summary?tz=Europe/Stockholm", "").LongestStreakDays)
	equal(t, 3, read[summary](s, "/v1/users/gnu/stats/summary?tz=Europe/Stockholm&to=1720000000", "").LongestStreakDays)
}

func TestTheRangeIncludesItsStartAndExcludesItsEnd(t *testing.T) {
	s := start(t, nil)
	seedStats(s, s.User("gnu"))

	got := read[summary](s, fmt.Sprintf("/v1/users/gnu/stats/summary?from=%d&to=%d", newYear+day+600, newYear+3*day+12*3600), "")
	equal(t, 2, got.Plays)
	equal(t, 626_000, got.ListeningMs)
	equal(t, 0, got.UnknownDurationPlays)

	empty := read[summary](s, "/v1/users/gnu/stats/summary?to=1000", "")
	equal(t, 0, empty.Plays)
	equal(t, 0, empty.ListeningMs)
	equal(t, nil, empty.FirstAt)
	equal(t, 0, empty.LongestStreakDays)
}

func TestTheCurrentStreakHasToReachYesterday(t *testing.T) {
	s := start(t, nil)
	user := s.User("hen")
	now := time.Now().Unix()
	// Noon UTC today, so a day is never crossed.
	noon := now - now%day + 12*3600

	s.submit(user,
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: noon - 3*day},
		catalog.Submission{Artist: "A", Title: "T", ListenedAt: noon - 2*day})
	equal(t, 0, read[summary](s, "/v1/users/hen/stats/summary", "").CurrentStreakDays)
	s.submit(user, catalog.Submission{Artist: "A", Title: "T", ListenedAt: noon - day})
	equal(t, 3, read[summary](s, "/v1/users/hen/stats/summary", "").CurrentStreakDays)
}

func TestTopListsOrderByPlaysThenName(t *testing.T) {
	s := start(t, nil)
	seedStats(s, s.User("ibis"))
	// Countries and years have no id and only albums and tracks an artist.
	type item struct {
		ID                   *int64  `json:"id"`
		Name                 string  `json:"name"`
		Artist               *string `json:"artist"`
		Plays                int64   `json:"plays"`
		ListeningMs          int64   `json:"listening_ms"`
		UnknownDurationPlays int64   `json:"unknown_duration_plays"`
	}
	top := func(list string) []item {
		t.Helper()
		return read[struct {
			Items []item `json:"items"`
		}](s, "/v1/users/ibis/top/"+list, "").Items
	}

	artists := top("artists")
	equal(t, 2, len(artists))
	equal(t, "Björk", artists[0].Name)
	equal(t, 2, artists[0].Plays)
	equal(t, 642_000, artists[0].ListeningMs)
	equal(t, "Portishead", artists[1].Name)
	equal(t, 305_000, artists[1].ListeningMs)
	equal(t, 1, artists[1].UnknownDurationPlays)

	albums := top("albums")
	equal(t, "Dummy", albums[0].Name)
	equal(t, "Portishead", *albums[0].Artist)
	equal(t, "Post", albums[1].Name)

	tracks := top("tracks")
	equal(t, 3, len(tracks))
	for i, want := range []string{"Hyperballad", "Glory Box", "Roads"} {
		equal(t, want, tracks[i].Name)
	}

	second := top("tracks?limit=1&offset=1")
	equal(t, 1, len(second))
	equal(t, "Glory Box", second[0].Name)

	// Unknown countries and years are left out.
	equal(t, 0, len(top("countries")))
	s.Exec("update artists set country = 'IS' where name = 'Björk'")
	s.Exec("update tracks set release_year = 1994 where title = 'Roads'")
	countries := top("countries")
	equal(t, 1, len(countries))
	equal(t, "IS", countries[0].Name)
	equal(t, 2, countries[0].Plays)
	years := top("years")
	equal(t, 1, len(years))
	equal(t, "1994", years[0].Name)
	equal(t, 1, years[0].Plays)
}

func TestAPlayWithoutADurationTakesThatOfItsTrack(t *testing.T) {
	s := start(t, nil)
	user := s.User("ibex")
	seedStats(s, user)
	s.submit(user, catalog.Submission{Artist: "Portishead", Title: "Roads", ListenedAt: newYear + 5*day})
	s.Exec("update tracks set duration_ms = 100_000 where title in ('Roads', 'Glory Box')")
	s.Exec("update tracks set release_year = 1994")
	s.Exec("update artists set country = 'GB'")
	s.Exec("insert into genres (name) values ('trip hop')")
	s.Exec("insert into track_genres select t.id, g.id, 1 from tracks t, genres g")

	// Roads was played once for 305 s and once for as long as the track, which Glory Box was too.
	const all = 2*321_000 + 305_000 + 2*100_000
	got := read[summary](s, "/v1/users/ibex/stats/summary", "")
	equal(t, 5, got.Plays)
	equal(t, all, got.ListeningMs)
	equal(t, 0, got.UnknownDurationPlays)
	equal(t, 2, got.Albums)
	equal(t, 3, got.Tracks)
	for list, want := range map[string]struct{ plays, ms int64 }{
		"artists": {3, 505_000}, "albums": {2, 405_000}, "tracks": {2, 642_000}, "genres": {5, all}, "countries": {5, all}, "years": {5, all},
	} {
		first := read[struct {
			Items []struct {
				Plays                int64 `json:"plays"`
				ListeningMs          int64 `json:"listening_ms"`
				UnknownDurationPlays int64 `json:"unknown_duration_plays"`
			} `json:"items"`
		}](s, "/v1/users/ibex/top/"+list, "").Items[0]
		equal(t, want.plays, first.Plays)
		equal(t, want.ms, first.ListeningMs)
		equal(t, 0, first.UnknownDurationPlays)
	}
}

func TestActivityIsBucketedInTheRequestedTimeZone(t *testing.T) {
	s := start(t, nil)
	seedStats(s, s.User("jay"))
	type bucket struct {
		Bucket               string `json:"bucket"`
		Plays                int64  `json:"plays"`
		ListeningMs          int64  `json:"listening_ms"`
		UnknownDurationPlays int64  `json:"unknown_duration_plays"`
	}
	const path = "/v1/users/jay/stats/activity?bucket="

	utc := read[[]bucket](s, path+"day", "")
	equal(t, 3, len(utc))
	for i, want := range []bucket{{Bucket: "2026-01-01", Plays: 1}, {Bucket: "2026-01-02", Plays: 2}, {Bucket: "2026-01-04", Plays: 1}} {
		equal(t, want.Bucket, utc[i].Bucket)
		equal(t, want.Plays, utc[i].Plays)
	}
	equal(t, 626_000, utc[1].ListeningMs)
	equal(t, 1, utc[2].UnknownDurationPlays)

	pacific := read[[]bucket](s, path+"day&tz=America/Los_Angeles", "")
	equal(t, 3, len(pacific))
	for i, plays := range []int64{2, 1, 1} {
		equal(t, plays, pacific[i].Plays)
	}

	// 2026-01-01 is a Thursday, so all four plays fall in the week of Monday 2025-12-29.
	weeks := read[[]bucket](s, path+"week", "")
	equal(t, 1, len(weeks))
	equal(t, "2025-12-29", weeks[0].Bucket)
	equal(t, "2026-01", read[[]bucket](s, path+"month", "")[0].Bucket)

	type numbered struct {
		Bucket int64 `json:"bucket"`
		Plays  int64 `json:"plays"`
	}
	for kind, want := range map[string][]numbered{
		"hour_of_day": {{0, 1}, {12, 2}, {23, 1}},
		"weekday":     {{4, 1}, {5, 2}, {7, 1}},
	} {
		if got := read[[]numbered](s, path+kind, ""); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", kind, got, want)
		}
	}
}

func TestInvalidStatsParametersAreRefusedAndPrivateStatsAreHidden(t *testing.T) {
	s := start(t, nil)
	seedStats(s, s.User("koi"))
	for _, path := range []string{
		"/v1/users/koi/stats/summary?tz=Mars/Olympus",
		"/v1/users/koi/stats/summary?from=abc",
		"/v1/users/koi/top/artists?limit=201",
		"/v1/users/koi/top/artists?offset=-1",
		"/v1/users/koi/stats/activity",
		"/v1/users/koi/stats/activity?bucket=year",
	} {
		s.want(400, s.request(http.MethodGet, path, ""))
	}
	s.want(404, s.request(http.MethodGet, "/v1/users/koi/top/moods", ""))

	s.Exec("update users set is_private = true")
	for _, path := range []string{"/v1/users/koi", "/v1/users/koi/stats/summary", "/v1/users/koi/top/artists", "/v1/users/koi/stats/activity?bucket=day"} {
		s.want(404, s.request(http.MethodGet, path, ""))
	}
}

func TestTimesNoDatabaseCanHoldAreRefusedNotCrashedOn(t *testing.T) {
	s := start(t, nil)
	s.User("lark")
	for _, path := range []string{
		"/v1/users/lark/stats/summary?from=-1000000000000",
		"/v1/users/lark/stats/summary?to=1000000000000000",
		"/v1/users/lark/scrobbles?before=-300000000000000000_1",
		"/v1/users/lark/scrobbles?before=9223372036854775807_1",
	} {
		s.want(400, s.request(http.MethodGet, path, ""))
	}
}
