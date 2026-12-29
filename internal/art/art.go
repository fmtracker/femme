// Package art finds cover art at Apple Music, Deezer and Spotify, then the Cover Art Archive. Images are
// only kept in memory.
package art

import (
	"context"
	_ "embed" // for the placeholder
	"errors"
	"net/http"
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
	timeout  = 5 * time.Second
	// eachTimeout is for all sources together, when an admin waits for them.
	eachTimeout = 8 * time.Second
	archive     = "coverartarchive"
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
	app     *app.App
	sources pipeline
	cache   *cache
}

// NewFinder returns a Finder that has read the state of its last run.
func NewFinder(a *app.App) *Finder {
	return &Finder{app: a, sources: sources(newClient(), a.Config), cache: newCache(24 * time.Hour)}
}

// sources are in the order they are asked. Spotify bans for a day when it is searched too much, so that
// only gets what the others lack.
func sources(c *client, conf config.Config) pipeline {
	return pipeline{
		newAppleMusic(c, conf.AppleMusicURL, conf.AppleMusicToken),
		connected{c},
		newDeezer(c, conf.DeezerURL),
		newSpotify(c, conf),
	}
}

func albumQuery(album db.ArtAlbumRow, size Size) query {
	q := query{Kind: kindAlbum, Artist: album.Artist, Album: album.Title, Size: size}
	for _, url := range album.SpotifyImages {
		q.Known = append(q.Known, spotifyImage{URL: url})
	}
	return q
}

// Album returns the cover of an album, or nil when no source has a usable one.
func (f *Finder) Album(ctx context.Context, album db.ArtAlbumRow, size Size) *Image {
	image := f.find(ctx, albumQuery(album, size))
	if image == nil {
		image = f.archived(ctx, album.Mbid, size)
	}
	return image
}

// archived is the cover at the Cover Art Archive, if there is one.
func (f *Finder) archived(ctx context.Context, mbid *string, size Size) *Image {
	if mbid == nil {
		return nil
	}
	return fetch(ctx, f.app.HTTP, archive, f.app.Config.CAAURL+"/release-group/"+*mbid+"/front-"+size.Pixels())
}

// AlbumFromEach asks each source again, or only the one of that name, and returns the covers they have.
func (f *Finder) AlbumFromEach(ctx context.Context, album db.ArtAlbumRow, size Size, only string) []*Image {
	ctx, cancel := context.WithTimeout(ctx, eachTimeout)
	defer cancel()
	images := f.fromEach(ctx, albumQuery(album, size), only)
	if only == "" || only == archive {
		if image := f.archived(ctx, album.Mbid, size); image != nil {
			images = append(images, image)
		}
	}
	return images
}

// ArtistFromEach is AlbumFromEach for the picture of an artist.
func (f *Finder) ArtistFromEach(ctx context.Context, name string, size Size, only string) []*Image {
	ctx, cancel := context.WithTimeout(ctx, eachTimeout)
	defer cancel()
	return f.fromEach(ctx, query{Kind: kindArtist, Artist: name, Size: size}, only)
}

func (f *Finder) fromEach(ctx context.Context, q query, only string) []*Image {
	var images []*Image
	for i, s := range f.sources {
		// Two sources are Spotify. A search there is spared when a play brought the images.
		had := slices.ContainsFunc(images, func(image *Image) bool { return image.Source == s.Name() })
		if had || (only != "" && only != s.Name()) {
			continue
		}
		// One share is for the Cover Art Archive.
		image, err := fetchWithShare(ctx, s, q, len(f.sources)-i+1)
		if err != nil {
			warn(q, err)
			continue
		}
		images = append(images, image)
	}
	return images
}

// Artist returns the picture of an artist, or nil when no source has a usable one.
func (f *Finder) Artist(ctx context.Context, name string, size Size) *Image {
	return f.find(ctx, query{Kind: kindArtist, Artist: name, Size: size})
}

// find asks the cache, then the sources.
func (f *Finder) find(ctx context.Context, q query) *Image {
	key := strings.ToLower(strings.Join([]string{string(q.Kind), q.Artist, q.Album, string(q.Size)}, "\x00"))
	if image, err := f.cache.Get(key); !errors.Is(err, errNotCached) {
		return image
	}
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

// fetch returns the image at url, or nil when the source does not have a usable one.
func fetch(ctx context.Context, client *http.Client, source, url string) *Image {
	answer, err := upstream.Do(ctx, client, upstream.Call{URL: url, Timeout: timeout, MaxBody: maxImage})
	if err != nil {
		if !errors.Is(err, upstream.ErrNotFound) {
			logx.Warn("art", "%s: %v", source, err)
		}
		return nil
	}
	image, _ := usable(source, answer)
	return image
}

var errNotImage = errors.New("not an image")

// usable is the image in an answer, which anyone may be shown.
func usable(source string, answer upstream.Response) (*Image, error) {
	contentType := objects.ImageType(answer.Body)
	// Both the label and the bytes must say image.
	if contentType == "" || !strings.HasPrefix(compat.Lower(answer.ContentType), contentType) {
		return nil, errNotImage
	}
	return &Image{Source: source, ContentType: contentType, Body: answer.Body}, nil
}
