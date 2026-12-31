// Package art finds cover art at Spotify, Deezer, Tidal, iTunes and the Cover Art Archive. Images are only
// kept in memory.
package art

import (
	"context"
	_ "embed" // for the placeholder
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/upstream"
)

const (
	maxImage = 10 * 1024 * 1024
	// timeout is for all sources together.
	timeout = 8 * time.Second
)

// Placeholder is an SVG image for when no source has one: a known album or artist always has an image.
//
//go:embed placeholder.svg
var Placeholder []byte

// Fetches are the requests that ask upstream. They hold connections, so only a few may wait at once.
type Fetches struct {
	mutex     sync.Mutex
	addresses []string // of the clients
}

const (
	maxFetches    = 16
	maxPerAddress = 8
)

// Take takes a place, or returns false when there is none left for this address.
func (f *Fetches) Take(address string) bool {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	same := 0
	for _, one := range f.addresses {
		if one == address {
			same++
		}
	}
	if same >= maxPerAddress || len(f.addresses) >= maxFetches {
		return false
	}
	f.addresses = append(f.addresses, address)
	return true
}

// Give gives a place of this address back.
func (f *Fetches) Give(address string) {
	f.mutex.Lock()
	defer f.mutex.Unlock()
	i := slices.Index(f.addresses, address)
	f.addresses = slices.Delete(f.addresses, i, i+1)
}

// Size is how large an image is asked for.
type Size string

// The sizes.
const (
	Small  Size = "small"
	Medium Size = "medium"
	Large  Size = "large"
)

// Pixels is the Cover Art Archive's thumbnail width, or empty for an unknown size.
func (s Size) Pixels() string {
	switch s {
	case Small:
		return "250"
	case Medium:
		return "500"
	case Large:
		return "1200"
	}
	return ""
}

// Image is one that can be sent, and where it comes from.
type Image struct {
	Source, ContentType string
	Body                []byte
	// Guess is art of something with another name, for when no source knows better.
	Guess bool
}

// Finder asks the sources. It remembers images, the limits of the sources and what Spotify answered, so
// a process has one.
type Finder struct {
	sources pipeline
	cache   *cache

	mu sync.Mutex
	// searches are under way. Whoever wants the same image waits for it instead of asking the sources too.
	searches map[string]*search
}

type search struct {
	done  chan struct{}
	image *Image // set before done is closed
}

// NewFinder returns a Finder that has read the state of its last run.
func NewFinder(a *app.App) *Finder {
	return &Finder{sources: sources(newClient(), a.Config), cache: newCache(24 * time.Hour), searches: map[string]*search{}}
}

// sources are in the order they are asked. First what a play named, then by how often the cover is the one
// that the Cover Art Archive has: Deezer 57 and iTunes 28 of the 58 and 28 it could be compared for, of the
// 100 albums most played in December 2026, where iTunes knew half as many. Tidal could not be compared. The
// archive itself is slow. Spotify bans for a day when it is searched too much, so it only gets what the others lack.
func sources(c *client, conf config.Config) pipeline {
	return pipeline{
		connected{c},
		named{newDeezer(c, conf.DeezerURL)},
		named{newTidal(c, conf)},
		named{newITunes(c, conf.ITunesURL)},
		archive{c, conf.CAAURL},
		newSpotify(c, conf),
	}
}

func albumQuery(album db.ArtAlbumRow, size Size) query {
	q := query{Kind: kindAlbum, Artist: album.Artist, Album: album.Title, Size: size, Mbid: album.Mbid, OtherNames: album.OtherNames}
	for _, url := range album.SpotifyImages {
		q.Known = append(q.Known, spotifyImage{URL: url})
	}
	return q
}

// Album returns the cover of an album, or nil when no source has a usable one.
func (f *Finder) Album(ctx context.Context, album db.ArtAlbumRow, size Size) *Image {
	return f.find(ctx, albumQuery(album, size))
}

// AlbumFromEach asks each source again, or only the one of that name, and returns the covers they have.
func (f *Finder) AlbumFromEach(ctx context.Context, album db.ArtAlbumRow, size Size, only string) []*Image {
	return f.fromEach(ctx, albumQuery(album, size), only)
}

// ArtistFromEach is AlbumFromEach for the picture of an artist.
func (f *Finder) ArtistFromEach(ctx context.Context, artist db.ArtArtistRow, size Size, only string) []*Image {
	return f.fromEach(ctx, query{Kind: kindArtist, Artist: artist.Name, OtherNames: artist.OtherNames, Size: size}, only)
}

func (f *Finder) fromEach(ctx context.Context, q query, only string) []*Image {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var images []*Image
	for i, s := range f.sources {
		// Two sources are Spotify. A search there is spared when a play brought the images.
		had := slices.ContainsFunc(images, func(image *Image) bool { return image.Source == s.Name() })
		if had || (only != "" && only != s.Name()) {
			continue
		}
		image, err := fetchWithShare(ctx, s, q, len(f.sources)-i)
		if err != nil {
			warn(q, err)
			continue
		}
		images = append(images, image)
	}
	return images
}

// Artist returns the picture of an artist, or nil when no source has a usable one.
func (f *Finder) Artist(ctx context.Context, artist db.ArtArtistRow, size Size) *Image {
	return f.find(ctx, query{Kind: kindArtist, Artist: artist.Name, OtherNames: artist.OtherNames, Size: size})
}

// Forget makes each image be asked for again, also those that Spotify was searched for.
func (f *Finder) Forget() {
	f.cache.clear()
	for _, s := range f.sources {
		if s, ok := s.(*spotify); ok {
			s.found.restore(nil)
			s.save()
		}
	}
}

// find asks the cache, then the sources.
func (f *Finder) find(ctx context.Context, q query) *Image {
	key := strings.ToLower(strings.Join([]string{string(q.Kind), q.Artist, q.Album, string(q.Size)}, "\x00"))
	f.mu.Lock()
	if image, err := f.cache.Get(key); !errors.Is(err, errNotCached) {
		f.mu.Unlock()
		return image
	}
	if other := f.searches[key]; other != nil {
		f.mu.Unlock()
		<-other.done
		return other.image
	}
	own := &search{done: make(chan struct{})}
	f.searches[key] = own
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.searches, key)
		f.mu.Unlock()
		close(own.done)
	}()
	own.image = f.search(ctx, q, key)
	return own.image
}

func (f *Finder) search(ctx context.Context, q query, key string) *Image {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	image, err := f.sources.Fetch(ctx, q)
	if err != nil {
		f.cache.SetError(key, err)
		warn(q, err)
		return nil
	}
	f.cache.Set(key, image)
	return image
}

func warn(q query, err error) {
	// A limit is logged once, when it begins.
	if !errors.Is(err, upstream.ErrNotFound) && !errors.Is(err, errNoAccess) && !errors.Is(err, errResting) {
		logx.Warn("art", "%s %q by %q: %v", q.Kind, q.Album, q.Artist, err)
	}
}

var errNotImage = errors.New("not an image")

// usable is the image in an answer, which anyone may be shown.
func usable(source string, answer upstream.Response) (*Image, error) {
	contentType := objects.CoverType(answer.Body)
	// Both the label and the bytes must say image.
	if contentType == "" || !strings.HasPrefix(compat.Lower(answer.ContentType), contentType) {
		return nil, errNotImage
	}
	return &Image{Source: source, ContentType: contentType, Body: answer.Body}, nil
}
