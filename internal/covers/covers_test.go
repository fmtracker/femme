package covers_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/covers"
)

func TestCoverThatComesWithAPlayIsReadStrictly(t *testing.T) {
	a := apptest.Start(t, nil)
	user := a.User("ann")
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n")) // iVBORw0KGgo=
	for _, c := range []struct {
		name, title, encoded string
		want                 covers.Outcome
		tracks               int64
	}{
		{"no padding", "T", strings.TrimRight(png, "="), "not_image", 0},
		{"line break", "T", png[:4] + "\r\n\r\n" + png[4:], "not_image", 0},
		{"trailing bits", "T", png[:10] + "p=", "not_image", 0},
		{"too large", "T", strings.Repeat("A", (covers.MaxImage/3+1)*4), "too_large", 0},
		{"bad name", " ", png, "no_track", 0},
		// These bytes are fine, so the track is there before they turn out to be no image.
		{"not an image", "T", "AAAA", "not_image", 1},
		{"an image", "T", png, "stored", 1},
		{"the same image", "t", png, "stored", 1},
	} {
		outcome, err := covers.SetEncoded(t.Context(), a.App, user, "A", c.title, c.encoded)
		if err != nil || outcome != c.want {
			t.Errorf("%s: %s, %v, want %s", c.name, outcome, err, c.want)
		}
		a.Expect(c.tracks, "select count(*) from tracks")
	}
	a.Expect(1, "select count(*) from covers where image = '\\x89504e470d0a1a0a'::bytea and size = 8")
	a.Expect(1, "select count from rate_limits where bucket = 'cover:' || $1::bigint", user)
}
