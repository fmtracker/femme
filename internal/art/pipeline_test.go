package art

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/upstream"
)

type stubSource struct {
	name  string
	art   *Image
	err   error
	calls *int
}

func (s stubSource) Name() string { return s.name }
func (s stubSource) Fetch(context.Context, query) (*Image, error) {
	if s.calls != nil {
		*s.calls++
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.art, nil
}

var q = query{Kind: kindAlbum, Artist: "x", Album: "y", Size: Large}

func TestSourcesPriority(t *testing.T) {
	var names []string
	for _, s := range sources(newClient(), config.Default()) {
		names = append(names, s.Name())
	}
	want := []string{"spotify", "deezer", "tidal", "itunes", "coverartarchive", "spotify"}
	if !slices.Equal(names, want) {
		t.Fatalf("order %v, want %v", names, want)
	}
}

func TestPipelineFirstHitStops(t *testing.T) {
	var calls int
	p := pipeline{
		stubSource{name: "a", err: errNoAccess},
		stubSource{name: "b", art: &Image{Source: "b"}},
		stubSource{name: "c", art: &Image{Source: "c"}, calls: &calls},
	}
	got, err := p.Fetch(t.Context(), q)
	if err != nil || got.Source != "b" {
		t.Fatalf("got %v, %v", got, err)
	}
	if calls != 0 {
		t.Fatalf("later source called %d times", calls)
	}
}

func TestPipelineGuessIsTheLastResort(t *testing.T) {
	guess := stubSource{name: "a", art: &Image{Source: "a", Guess: true}}
	for _, c := range []struct {
		next stubSource
		want string
	}{
		{stubSource{name: "b", art: &Image{Source: "b"}}, "b"},
		{stubSource{name: "b", err: upstream.ErrNotFound}, "a"},
		{stubSource{name: "b", err: errResting}, "a"},
	} {
		got, err := pipeline{guess, c.next}.Fetch(t.Context(), q)
		if err != nil || got.Source != c.want {
			t.Fatalf("after %v: got %v, %v; want %s", c.next.err, got, err, c.want)
		}
	}
}

func TestAlike(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"Stoney - Deluxe", "Stoney (Deluxe)", true},
		{"PA K - Single", "PA K", true},
		{"J Balvin", "J. Balvin", true},
		{"1989", "1989 (Taylor's Version)", false},
		{"ye", "Yéyé", false},
		{"+", "=", false},
	} {
		if got := alike(c.a, c.b); got != c.want {
			t.Errorf("alike(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

type hangSource struct{}

func (hangSource) Name() string { return "hang" }
func (hangSource) Fetch(ctx context.Context, _ query) (*Image, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPipelineSlowSourceDoesNotStarveFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	p := pipeline{hangSource{}, stubSource{name: "deezer", art: &Image{Source: "deezer"}}}
	got, err := p.Fetch(ctx, q)
	if err != nil || got.Source != "deezer" {
		t.Fatalf("got %v, %v; want deezer fallback", got, err)
	}
}

func TestPipelineErrors(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		name string
		errs []error
		want error
	}{
		{"empty", nil, upstream.ErrNotFound},
		{"all not found", []error{upstream.ErrNotFound, upstream.ErrNotFound}, upstream.ErrNotFound},
		{"all unavailable", []error{errNoAccess, errNoAccess}, errNoAccess},
		{"unavailable then not found", []error{errNoAccess, upstream.ErrNotFound}, upstream.ErrNotFound},
		{"upstream wins over not found", []error{upstream.ErrNotFound, boom}, boom},
		{"upstream before not found", []error{boom, upstream.ErrNotFound}, boom},
		{"wrapped not found", []error{fmt.Errorf("x: %w", upstream.ErrNotFound)}, upstream.ErrNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var p pipeline
			for i, err := range c.errs {
				p = append(p, stubSource{name: fmt.Sprint(i), err: err})
			}
			_, err := p.Fetch(t.Context(), q)
			if !errors.Is(err, c.want) {
				t.Fatalf("got %v, want %v", err, c.want)
			}
		})
	}
}

func TestCache(t *testing.T) {
	c := newCache(time.Minute)
	if _, err := c.Get("k"); !errors.Is(err, errNotCached) {
		t.Fatalf("expected miss")
	}
	c.Set("k", &Image{Body: []byte("x")})
	if got, err := c.Get("k"); err != nil || string(got.Body) != "x" {
		t.Fatalf("expected hit")
	}
}

func TestCacheBounded(t *testing.T) {
	c := newCache(time.Hour)
	for i := range cacheMaxEntries + 100 {
		c.Set(fmt.Sprint(i), &Image{})
	}
	if n := len(c.items); n > cacheMaxEntries {
		t.Fatalf("cache has %d entries, max %d", n, cacheMaxEntries)
	}
}

func TestCacheBoundsBytes(t *testing.T) {
	c := newCache(time.Hour)
	for i := range 100 {
		c.Set(fmt.Sprint(i), &Image{Body: make([]byte, 1<<20)})
	}
	if len(c.items) != 64 {
		t.Fatalf("kept %d images of 1 MiB, want 64", len(c.items))
	}
	if _, err := c.Get("99"); err != nil {
		t.Fatal("the newest image is gone")
	}
	for range 100 {
		c.Set("99", &Image{Body: make([]byte, 1<<20)})
	}
	if len(c.items) != 64 {
		t.Fatalf("replacing one image left %d, want 64", len(c.items))
	}
}

// byName has art of some artists, and counts how often it is asked.
type byName struct {
	art   map[string]*Image
	calls *int
}

func (byName) Name() string { return "byName" }

func (s byName) Fetch(_ context.Context, q query) (*Image, error) {
	*s.calls++
	if image := s.art[q.Artist]; image != nil {
		return image, nil
	}
	return nil, upstream.ErrNotFound
}

func TestNamedTriesTheOtherNamesOfAnArtist(t *testing.T) {
	ye, kanye, guess := &Image{}, &Image{}, &Image{Guess: true}
	for _, c := range []struct {
		art   map[string]*Image
		want  *Image
		calls int
	}{
		{map[string]*Image{"Ye": ye, "Kanye West": kanye}, ye, 1},
		{map[string]*Image{"Kanye West": kanye}, kanye, 2},
		{map[string]*Image{"Ye": guess, "Kanye West": kanye}, kanye, 2},
		{map[string]*Image{"Ye": guess}, guess, 3},
		{map[string]*Image{"Yeezy": guess}, guess, 3},
	} {
		calls := 0
		got, err := named{byName{c.art, &calls}}.Fetch(t.Context(), query{Artist: "Ye", OtherNames: []string{"Kanye West", "Yeezy"}})
		if got != c.want || err != nil || calls != c.calls {
			t.Errorf("%v: got %v, %v after %d calls, want %d", c.art, got, err, calls, c.calls)
		}
	}
	calls := 0
	if _, err := (named{byName{nil, &calls}}).Fetch(t.Context(), query{Artist: "Ye", OtherNames: []string{"Kanye West"}}); !errors.Is(err, upstream.ErrNotFound) || calls != 2 {
		t.Errorf("nothing: got %v after %d calls", err, calls)
	}
	// One that limits requests is not asked on.
	calls = 0
	if _, err := (named{stubSource{name: "a", err: errResting, calls: &calls}}).Fetch(t.Context(), query{Artist: "Ye", OtherNames: []string{"Kanye West"}}); !errors.Is(err, errResting) || calls != 1 {
		t.Errorf("resting: got %v after %d calls", err, calls)
	}
}
