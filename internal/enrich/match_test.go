package enrich

import (
	"math"
	"testing"
)

func TestCandidatesAreRankedByAlbumDurationDisambiguationDateAndScore(t *testing.T) {
	album, length := "lp", int32(200_000)
	want := wanted{title: "song", artist: "band", album: &album, durationMs: &length}
	with := func(change func(*candidate)) candidate {
		c := candidate{title: "song", credit: "band", firstArtist: "band"}
		change(&c)
		return c
	}
	otherTitle := with(func(c *candidate) { c.title = "songlive" })
	otherArtist := with(func(c *candidate) { c.credit, c.firstArtist = "cover", "cover" })
	featuring := with(func(c *candidate) { c.credit = "bandfeatguest" })
	onOurs := with(func(c *candidate) { c.albums = []string{"other", "lp"} })
	near := with(func(c *candidate) { c.durationMs = new(int64(205_000)) })
	far := with(func(c *candidate) { c.durationMs = new(int64(205_001)) })
	absurd := with(func(c *candidate) { c.durationMs = new(int64(math.MinInt64)) })
	noted := with(func(c *candidate) { c.disambiguation = "live" })
	early := with(func(c *candidate) { c.firstReleaseDate = "1990-01-01" })
	late := with(func(c *candidate) { c.firstReleaseDate = "1991" })
	plain := with(func(c *candidate) { c.score = 10 })
	scored := with(func(c *candidate) { c.score = 90 })

	for name, test := range map[string]struct {
		candidates []candidate
		best       int
	}{
		"other names":           {[]candidate{otherTitle, otherArtist}, -1},
		"featuring":             {[]candidate{featuring}, 0},
		"album":                 {[]candidate{near, onOurs}, 1},
		"absurd duration":       {[]candidate{absurd, near}, 1},
		"duration before notes": {[]candidate{noted, near}, 1},
		"duration":              {[]candidate{far, near}, 1},
		"disambiguation":        {[]candidate{noted, plain}, 1},
		"date":                  {[]candidate{late, early}, 1},
		"no date is the latest": {[]candidate{plain, late}, 1},
		"score":                 {[]candidate{plain, scored}, 1},
	} {
		if got := pickRecording(want, test.candidates); got != test.best {
			t.Errorf("%s: got %d, want %d", name, got, test.best)
		}
	}
}
