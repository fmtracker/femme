package imports

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
)

// fixture is a fresh, migrated database with one user, whose id is 1.
type fixture struct {
	*testing.T
	app *app.App
}

func start(t *testing.T) fixture {
	t.Helper()
	admin := os.Getenv("TEST_DATABASE_URL")
	if admin == "" {
		t.Skip("TEST_DATABASE_URL is not set; run through scripts/with-postgres.sh")
	}
	ctx := context.Background()
	name := "femme_t_" + strings.ToLower(rand.Text())
	onServer := func(sql string) {
		conn, err := pgx.Connect(ctx, admin)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close(ctx) }()
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	onServer("create database " + name)
	t.Cleanup(func() { onServer("drop database " + name + " with (force)") })
	c, err := config.FromEnv(func(key string) string {
		if key == "FEMME_DATABASE_URL" {
			return admin[:strings.LastIndexByte(admin, '/')+1] + name
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	var pool *pgxpool.Pool
	if pool, err = app.Open(ctx, c.DatabaseURL, 8); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	f := fixture{t, app.New(c, pool)}
	f.exec("insert into users (username, username_key, password_hash) values ('ada', 'ada', 'unused')")
	return f
}

func (f fixture) exec(sql string) {
	f.Helper()
	if _, err := f.app.Pool.Exec(context.Background(), sql); err != nil {
		f.Fatal(err)
	}
}

func (f fixture) count(want int64, sql string) {
	f.Helper()
	var got int64
	if err := f.app.Pool.QueryRow(context.Background(), sql).Scan(&got); err != nil {
		f.Fatal(err)
	}
	if got != want {
		f.Errorf("%s = %d, want %d", sql, got, want)
	}
}

func (f fixture) play(artist, title string, at int64) {
	f.Helper()
	outcomes, err := scrobbles.Submit(context.Background(), f.app, 1, scrobbles.SourceNative, []catalog.Submission{{Artist: artist, Title: title, ListenedAt: at}})
	if err != nil || outcomes[0] != scrobbles.OutcomeAccepted {
		f.Fatal(outcomes, err)
	}
}

func (f fixture) queue(want Outcome, file string) int64 {
	f.Helper()
	id, outcome, err := Queue(context.Background(), f.app, 1, []byte(file))
	if err != nil || outcome != want {
		f.Fatalf("%.80q is %q, %v", file, outcome, err)
	}
	return id
}

func (f fixture) storeAll() {
	f.Helper()
	for {
		more, err := StoreNext(context.Background(), f.app)
		if err != nil {
			f.Fatal(err)
		}
		if !more {
			return
		}
	}
}

// brings stores a file and compares what became of its entries.
func (f fixture) brings(accepted, duplicates, ignored int32, file string) {
	f.Helper()
	id := f.queue(OutcomeQueued, file)
	f.storeAll()
	f.result(id, accepted, duplicates, ignored)
}

func (f fixture) result(id int64, accepted, duplicates, ignored int32) {
	f.Helper()
	got, err := f.app.Queries().TransfersImport(context.Background(), db.TransfersImportParams{ID: id, UserID: 1})
	if err != nil {
		f.Fatal(err)
	}
	if got.FinishedAt == nil {
		f.Error("the import is not finished")
	}
	if got.Accepted != accepted || got.Duplicates != duplicates || got.Ignored != ignored || got.Total != accepted+duplicates+ignored {
		f.Errorf("accepted %d, duplicates %d, ignored %d of %d; want %d, %d, %d", got.Accepted, got.Duplicates, got.Ignored, got.Total, accepted, duplicates, ignored)
	}
}

func TestLovesFollowCorrectionsMadeBeforeThem(t *testing.T) {
	f := start(t)
	f.play("Old", "T", 1_700_000_000)
	if _, outcome, err := corrections.Add(context.Background(), f.app, 1, catalog.Artists, corrections.Name{Artist: "Old"}, corrections.Name{Artist: "New"}); err != nil || outcome != corrections.OutcomeAdded {
		t.Fatal(outcome, err)
	}
	f.brings(3, 0, 0, `{"type":"love","kind":"tracks","artist":"Old","title":"T"}
{"type":"love","kind":"albums","artist":"Old","title":"LP"}
{"type":"love","kind":"artists","artist":"Old"}`)
	f.count(3, "select count(*) from loves l left join tracks t on l.kind = 'tracks' and t.id = l.item_id left join albums al on l.kind = 'albums' and al.id = l.item_id join artists a on a.id = coalesce(t.artist_id, al.artist_id, l.item_id) where a.name = 'New'")
}

func TestListenBrainzAndSpotifyFilesDoNotCountAPlayTwice(t *testing.T) {
	f := start(t)
	// Stored by a player already, two seconds off what Spotify says.
	f.play("Phoebe Bridgers", "Motion Sickness", 1_727_935_741)
	f.brings(1, 1, 3, `[
 {"ts":"2024-10-03T06:12:48Z","platform":"Android OS","ms_played":229813,"master_metadata_track_name":"Motion Sickness","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Stranger in the Alps","episode_name":null,"shuffle":true,"incognito_mode":false},
 {"ts":"2024-10-03T06:17:48Z","ms_played":180000,"master_metadata_track_name":"Kyoto","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher","incognito_mode":false},
 {"ts":"2024-10-03T06:18:00Z","ms_played":5120,"master_metadata_track_name":"Skipped","master_metadata_album_artist_name":"Phoebe Bridgers","master_metadata_album_album_name":"Punisher"},
 {"ts":"2024-10-03T07:00:00Z","ms_played":1800000,"master_metadata_track_name":null,"master_metadata_album_artist_name":null,"episode_name":"A podcast"},
 {"ts":"2024-10-03T08:00:00Z","ms_played":200000,"master_metadata_track_name":"Secret","master_metadata_album_artist_name":"Phoebe Bridgers","incognito_mode":true}
]`)
	// The start: 06:17:48 less three minutes.
	f.count(1, "select count(*) from scrobbles s join tracks t on t.id = s.track_id where t.title = 'Kyoto' and s.source = 'import' and s.listened_at = to_timestamp(1727936088)")

	f.brings(1, 1, 1, `{"inserted_at":1727936300,"listened_at":1727936090.0,"recording_msid":"x","track_metadata":{"artist_name":"Phoebe Bridgers","track_name":"Kyoto","release_name":"Punisher","additional_info":{"duration":"odd","submission_client":"web"},"mbid_mapping":null}}
{"inserted_at":1727937000,"listened_at":1727937000.0,"recording_msid":"y","track_metadata":{"artist_name":"Boygenius","track_name":"Not Strong Enough","additional_info":{"duration_ms":234000,"recording_mbid":"0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11"}}}
not json`)
	f.count(1, "select count(*) from tracks where mbid = '0f1bd5d1-8c5f-4c5b-9d5b-6d0e3f3f5a11'")
	f.count(1, "select count(*) from scrobbles where duration_ms = 234000")
}

func TestExportToolsForLastfm(t *testing.T) {
	f := start(t)
	// Stored by a player already, two seconds off.
	f.play("Björk", "Jóga", 1_213_031_762)
	const (
		header = "uts,utc_time,artist,artist_mbid,album,album_mbid,track,track_mbid\r\n"
		rows   = `"1213031760","09 Jun 2008, 17:16","Björk","87c5dedd-371d-4a53-9f7f-80522fb7f3cb","Homogenic","","Jóga",""` + "\r\n" +
			`"1213032000","09 Jun 2008, 17:20","Godspeed, You","","The ""Best""` + "\n" + `Of","","Say ""Hi""",""` + "\r\n" +
			`"1108290000","13 Feb 2005, 10:20","Old","","","","Song",""` + "\r\n" +
			`"1108290001","13 Feb 2005, 10:20","Old","","","","Song",""` + "\r\n"
	)
	f.brings(3, 1, 1, header+rows+`"soon","","A","","","","B",""`+"\r\n")
	f.count(1, `select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
		where a.name = 'Godspeed, You' and t.title = 'Say "Hi"' and s.listened_at = to_timestamp(1213032000) and s.source = 'import'`)

	// The rest of a split file has no header, and the same history can come as JSON.
	f.brings(0, 4, 0, rows)
	const (
		track   = `{"artist":{"mbid":"","#text":"Godspeed, You"},"streamable":"0","image":[{"size":"small","#text":""}],"mbid":"","album":{"mbid":"","#text":""},"name":"Say \"Hi\"","url":"","date":{"uts":"1213032000","#text":"09 Jun 2008, 17:20"}}`
		playing = `{"artist":{"#text":"X"},"album":{"#text":""},"name":"Y","@attr":{"nowplaying":"true"}}`
	)
	for _, file := range []string{
		`[{"track":[` + playing + "," + track + `],"@attr":{"user":"q","totalPages":"1"}}]`,
		`[{"@attr":{"user":"q"},"track":` + track + "}]",
		"[[" + playing + "," + track + "],[]]",
		// mainstream.ghan.nl writes a page of one track as the track.
		"[[" + playing + "]," + track + "]",
		"[" + track + "]",
	} {
		f.brings(0, 1, 0, file)
	}

	// Only the minute is known, so the first is the play at 17:20:00 and the second is new.
	f.brings(1, 1, 0, "[Unknown],,Now,\n\"Godspeed, You\",,\"Say \"\"Hi\"\"\",\"09 Jun 2008, 17:20\"\n[Unknown],,Then,\"10 Jun 2008, 08:00\"\n")

	// It drops the second that keeps repeats of an undated track apart. The first two are stored already.
	repeats := strings.Repeat("Old,,Song,\"13 Feb 2005, 10:20\"\n", 3)
	f.brings(1, 2, 0, repeats)
	f.brings(0, 3, 0, repeats)
	// Names that look like the start of JSON.
	for _, artist := range []string{"{proof}", "[] "} {
		f.brings(1, 0, 0, artist+",,Song,\"10 Jun 2008, 08:00\"\n")
	}

	// Loved tracks never become plays.
	f.count(8, "select count(*) from scrobbles")
	f.queue(OutcomeNotAnImport, header+`"1213031760","09 Jun 2008, 17:16","Björk","","","","Hunter",""`+"\r\n")
	f.brings(1, 0, 0, `[{"track":[{"artist":{"url":"","name":"Björk","mbid":""},"date":{"uts":"1213031760","#text":""},"mbid":"","url":"","name":"Hunter"}],"@attr":{"user":"q"}}]`)
	f.count(8, "select count(*) from scrobbles")
	f.count(1, "select count(*) from loves l join tracks x on x.id = l.item_id where l.kind = 'tracks' and x.title = 'Hunter' and l.loved_at = to_timestamp(1213031760)")
}

func TestAppleMusicsDaysBecomePlaysInTheirHours(t *testing.T) {
	f := start(t)
	const (
		header = "Country,Track Identifier,Media type,Date Played,Hours,Play Duration Milliseconds,End Reason Type,Source Type,Play Count,Skip Count,Ignore For Recommendations,Track Reference,Track Description\n"
		azul   = "Mexico,1670252659,AUDIO,20230417,\"11, 12, 17\",561678,NATURAL_END_OF_TRACK,IPHONE,3,0,false,1670252659,\"Junior H & Peso Pluma - El Azul\"\n"
		// Also played at 11, but it ended another way. Three plays in one hour, where the title has the
		// separator and the artist a comma. Counted twice, but there was time for one play.
		rest = "Mexico,1670252659,AUDIO,20230417,11,60000,PLAYBACK_MANUALLY_PAUSED,\"IPHONE, WINDOWS\",1,0,false,1670252659,\"Junior H & Peso Pluma - El Azul\"\n" +
			"Mexico,2,AUDIO,20230418,23,600000,NATURAL_END_OF_TRACK,ANDROID,3,0,false,N/A,\"Tyler, The Creator - EARFQUAKE - Live\"\n" +
			"Mexico,3,AUDIO,20230419,9,45000,NATURAL_END_OF_TRACK,ANDROID,2,1,false,N/A,A - Short\n"
		leftOut = "Mexico,4,AUDIO,20230417,11,4000,TRACK_SKIPPED_FORWARDS,IPHONE,0,1,false,4,A - Skipped\n" +
			"Mexico,5,AUDIO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,true,5,A - Secret\n" +
			"Mexico,6,VIDEO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,6,A - Film\n" +
			"Mexico,7,AUDIO,20230417,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,7,N/A\n" +
			"Mexico,8,AUDIO,20231317,11,200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,8,A - Month 13\n" +
			"Mexico,9,AUDIO,20230417,\"24, x\",200000,NATURAL_END_OF_TRACK,IPHONE,1,0,false,9,A - No hour\n"
	)
	f.brings(3, 0, 0, header+azul)
	for _, hour := range []int{11, 12, 17} {
		f.count(1, fmt.Sprintf(`select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id
			where a.name = 'Junior H & Peso Pluma' and t.title = 'El Azul' and date_trunc('hour', s.listened_at at time zone 'UTC') = '2023-04-17 %d:00'`, hour))
	}
	f.count(3, "select count(*) from scrobbles where played_ms = 187226 and client = 'Apple Music' and source = 'import'")

	// A newer export, its rows in another order.
	f.brings(5, 3, 6, header+rest+leftOut+azul)
	f.count(3, "select count(*) from scrobbles s join tracks t on t.id = s.track_id join artists a on a.id = t.artist_id where a.name = 'Tyler, The Creator' and t.title = 'EARFQUAKE - Live' and s.listened_at >= '2023-04-18 23:00Z' and s.listened_at < '2023-04-19 00:00Z'")
	// The rest of a split file has no header.
	f.brings(0, 8, 0, azul+rest)
	// An hour holds 120 plays of a track, and a made-up count ends there.
	f.brings(120, 0, 1, "Mexico,3,AUDIO,20230420,9,99999999999999,NATURAL_END_OF_TRACK,ANDROID,99999999999,0,false,N/A,A - Loop\n")
}

func TestACoverMayComeBeforeItsPlay(t *testing.T) {
	f := start(t)
	f.brings(1, 0, 0, `{"type":"cover","artist":"A","title":"T","image":"iVBORw0KGgo="}`)
	f.play("A", "T", 1_700_000_000)
	f.count(1, "select count(*) from scrobbles s join covers c on c.track_id = s.track_id and c.user_id = s.user_id")
}

func TestUploadsHaveLimits(t *testing.T) {
	f := start(t)
	const line = `{"artist":"A","title":"T","listened_at":1700000000}` + "\n"
	for _, bad := range []string{"", "hello", "[]", "[1]", "{}", `[{"artist":"A"}]`, "[" + line} {
		f.queue(OutcomeNotAnImport, bad)
	}
	for range f.app.Values().ImportsWaiting {
		f.queue(OutcomeQueued, line)
	}
	f.queue(OutcomeTooMany, line)
	f.count(int64(f.app.Values().ImportsWaiting), "select count(*) from import_parts")
}

func TestAPartThatCannotBeStoredIsGivenUp(t *testing.T) {
	f := start(t)
	f.exec("alter table scrobbles add check (duration_ms <> 666)")
	var file strings.Builder
	for i := range 501 {
		duration := 1000
		if i == 0 {
			duration = 666
		}
		fmt.Fprintf(&file, `{"artist":"A","title":"T","listened_at":%d,"duration_ms":%d}`+"\n", 1_700_000_000+i, duration)
	}
	id := f.queue(OutcomeQueued, file.String())
	for range 10 {
		f.storeAll()
		f.exec("update import_parts set due_at = now()")
	}
	f.result(id, 1, 0, 500)
}
