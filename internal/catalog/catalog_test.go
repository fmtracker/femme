package catalog_test

import (
	"io/fs"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/db"
)

func resolve(t *testing.T, a *apptest.App, item catalog.Submission) catalog.Resolved {
	t.Helper()
	ids, err := catalog.Resolve(t.Context(), a.Queries(), item)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestKeysIgnoreCaseSpacingAndUnicodeForm(t *testing.T) {
	a := apptest.Start(t, nil)
	for _, c := range []struct{ function, input, want string }{
		{"text_key", "  BJÖRK ", "björk"},
		{"text_key", "Sigur \t  Ro\u0301s", "sigur rós"},
		{"match_key", "AC/DC", "acdc"},
		{"match_key", "!!!", "!!!"},
	} {
		var got string
		if err := a.Pool.QueryRow(t.Context(), "select "+c.function+"($1)", c.input).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("%s(%q) is %q, want %q", c.function, c.input, got, c.want)
		}
	}
}

func TestComposedAndDecomposedSpellingsAreOneArtist(t *testing.T) {
	a := apptest.Start(t, nil)
	composed := resolve(t, a, catalog.Submission{Artist: "Bj\u00f6rk", Title: "Joga"})
	decomposed := resolve(t, a, catalog.Submission{Artist: "Bjo\u0308rk", Title: "JOGA"})
	if composed.TrackID != decomposed.TrackID {
		t.Errorf("tracks %d and %d", composed.TrackID, decomposed.TrackID)
	}
	a.Expect(1, "select count(*) from artists")
}

func TestOneTitleByTwoArtistsIsTwoTracksAndAlbumsBelongToTheAlbumArtist(t *testing.T) {
	a := apptest.Start(t, nil)
	first := resolve(t, a, catalog.Submission{Artist: "A", Title: "Home", Album: new("Mix"), AlbumArtist: new("Various")})
	second := resolve(t, a, catalog.Submission{Artist: "B", Title: "Home", Album: new("Mix"), AlbumArtist: new("Various")})
	if first.TrackID == second.TrackID || *first.AlbumID != *second.AlbumID {
		t.Errorf("tracks %d and %d on albums %d and %d", first.TrackID, second.TrackID, *first.AlbumID, *second.AlbumID)
	}
	if ids := resolve(t, a, catalog.Submission{Artist: "A", Title: "Home"}); ids.AlbumID != nil {
		t.Errorf("album %d for a play without one", *ids.AlbumID)
	}
	a.Expect(1, "select count(*) from albums al join artists a on a.id = al.artist_id where a.name = 'Various'")
}

func TestClientsMbidFillsInOnceAndItsDurationNeverCountsForEveryone(t *testing.T) {
	a := apptest.Start(t, nil)
	resolve(t, a, catalog.Submission{Artist: "A", Title: "T"})
	resolve(t, a, catalog.Submission{Artist: "A", Title: "T", DurationMs: new(int32(1000)), RecordingMbid: new("0c2d646a-83c2-4a46-adb0-3f89e9670768")})
	resolve(t, a, catalog.Submission{Artist: "A", Title: "T", RecordingMbid: new("7fb3ad99-7c1e-4cb5-81d5-32021ebecf4d")})
	a.Expect(1, "select count(*) from tracks where duration_ms is null and mbid = '0c2d646a-83c2-4a46-adb0-3f89e9670768'")
}

func TestTrackLengthsFromBeforeMigration15AreDroppedOrLookedUpAgain(t *testing.T) {
	a := apptest.Start(t, nil)
	a.Exec("drop schema public cascade")
	a.Exec("create schema public")
	names, err := fs.Glob(db.Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, name := range names[:14] {
		data, err := fs.ReadFile(db.Migrations(), name)
		if err != nil {
			t.Fatal(err)
		}
		old[name] = &fstest.MapFile{Data: data}
	}
	if err := db.Migrate(t.Context(), a.Pool, old); err != nil {
		t.Fatal(err)
	}
	a.Exec("insert into artists (name, name_key) values ('A', 'a')")
	a.Exec("insert into tracks (artist_id, title, title_key, duration_ms, enrich_state) values (1, 'P', 'p', 1, 'pending'), (1, 'N', 'n', 1, 'no_match'), (1, 'D', 'd', 1, 'done')")
	if err := db.Migrate(t.Context(), a.Pool, db.Migrations()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := a.Pool.QueryRow(t.Context(), "select string_agg(title || ' ' || enrich_state || ' ' || coalesce(duration_ms, 0), ', ' order by id) from tracks").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "P pending 0, N no_match 0, D pending 1"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEightConcurrentResolvesOfOneNewTrackGiveOneRow(t *testing.T) {
	a := apptest.Start(t, nil)
	var group sync.WaitGroup
	var tracks [8]int64
	for i := range tracks {
		group.Go(func() {
			ids, err := catalog.Resolve(t.Context(), a.Queries(), catalog.Submission{Artist: "New", Title: "Song", Album: new("Debut")})
			if err != nil {
				t.Error(err)
			}
			tracks[i] = ids.TrackID
		})
	}
	group.Wait()
	for _, id := range tracks {
		if id != tracks[0] {
			t.Errorf("tracks %v", tracks)
			break
		}
	}
	a.Expect(1, "select count(*) from tracks")
	a.Expect(1, "select count(*) from artists")
	a.Expect(1, "select count(*) from albums")
}

func TestOldTitlesLeadToTheirItem(t *testing.T) {
	a := apptest.Start(t, nil)
	ids := resolve(t, a, catalog.Submission{Artist: "A", Title: "New", Album: new("New LP")})
	a.Exec("insert into title_aliases (kind, artist_id, title_key, title, item_id) values ('tracks', $1, 'old', 'Old', $2), ('albums', $1, 'old lp', 'Old LP', $3)", ids.Artists[0], ids.TrackID, *ids.AlbumID)
	again := resolve(t, a, catalog.Submission{Artist: "A", Title: "OLD", Album: new("old LP")})
	if again.TrackID != ids.TrackID || *again.AlbumID != *ids.AlbumID {
		t.Errorf("resolved to %d and %d, want %d and %d", again.TrackID, *again.AlbumID, ids.TrackID, *ids.AlbumID)
	}
	for title, want := range map[string]*int64{"old": &ids.TrackID, "new": &ids.TrackID, "old lp": nil} {
		id, err := catalog.FindByName(t.Context(), a.Queries(), catalog.Tracks, "a", title)
		if err != nil || (id == nil) != (want == nil) || id != nil && *id != *want {
			t.Errorf("track %q is %v, %v, want %v", title, id, err, want)
		}
	}
}
