// Package art finds cover art at liebe, then the Cover Art Archive. Nothing of it is stored here; liebe
// caches.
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
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/objects"
	"github.com/fmtracker/femme/internal/upstream"
)

const (
	maxImage = 10 * 1024 * 1024
	timeout  = 5 * time.Second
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
}

// Album returns the cover of an album, or nil when no source has a usable one.
func Album(ctx context.Context, a *app.App, artist, title string, mbid *string, size Size) *Image {
	url := a.Config.LiebeURL + "/art/album?artist=" + compat.Encode(artist) + "&album=" + compat.Encode(title) + "&size=" + string(size)
	image := fetch(ctx, a, "liebe", url)
	if image == nil && mbid != nil {
		image = fetch(ctx, a, "coverartarchive", a.Config.CAAURL+"/release-group/"+*mbid+"/front-"+size.Pixels())
	}
	return image
}

// Artist returns the picture of an artist, or nil when no source has a usable one.
func Artist(ctx context.Context, a *app.App, name string, size Size) *Image {
	return fetch(ctx, a, "liebe", a.Config.LiebeURL+"/art/artist?artist="+compat.Encode(name)+"&size="+string(size))
}

// fetch returns the image at url, or nil when the source does not have a usable one.
func fetch(ctx context.Context, a *app.App, source, url string) *Image {
	answer, err := upstream.Do(ctx, a.HTTP, upstream.Call{URL: url, Timeout: timeout, MaxBody: maxImage})
	if err != nil {
		if !errors.Is(err, upstream.ErrNotFound) {
			logx.Warn("art", "%s: %v", source, err)
		}
		return nil
	}
	contentType := objects.ImageType(answer.Body)
	// Both the label and the bytes must say image.
	if contentType == "" || !strings.HasPrefix(compat.Lower(answer.ContentType), contentType) {
		return nil
	}
	return &Image{Source: source, ContentType: contentType, Body: answer.Body}
}
