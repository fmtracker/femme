package art

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// Apple allows about 20 searches a minute.
const (
	itunesPerSec = 1.0 / 3
	itunesBurst  = 5
)

// itunes needs no credentials. It has no pictures of artists.
type itunes struct {
	HTTP    *client
	BaseURL string
	budget  *budget
}

func newITunes(c *client, baseURL string) *itunes {
	return &itunes{HTTP: c, BaseURL: baseURL, budget: newBudget(itunesPerSec, itunesBurst)}
}

func (s *itunes) Name() string { return "itunes" }

type itunesAlbum struct {
	Artist  string `json:"artistName"`
	Title   string `json:"collectionName"`
	Artwork string `json:"artworkUrl100"`
}

func (s *itunes) Fetch(ctx context.Context, q query) (*Image, error) {
	if q.Kind != kindAlbum {
		return nil, errNoAccess
	}
	if !s.budget.take() {
		return nil, fmt.Errorf("itunes: over local request budget: %w", errResting)
	}
	var out struct {
		Results []itunesAlbum `json:"results"`
	}
	u := s.BaseURL + "/search?country=US&media=music&entity=album&limit=5&term=" + url.QueryEscape(q.Artist+" "+q.Album)
	if err := s.HTTP.getJSON(ctx, u, "", &out); err != nil {
		return nil, err
	}
	found, guess, err := best(out.Results, q, func(a itunesAlbum) ([]string, string) { return []string{a.Artist}, a.Title })
	if err != nil {
		return nil, err
	}
	image, err := s.HTTP.image(ctx, s.Name(), itunesImageURL(found.Artwork, q.Size))
	if err != nil {
		return nil, err
	}
	image.Guess = guess
	return image, nil
}

// itunesImageURL asks for another size than the one of 100 pixels that a search names.
func itunesImageURL(artwork string, size Size) string {
	width := "1200x1200bb"
	switch size {
	case Small:
		width = "200x200bb"
	case Medium:
		width = "600x600bb"
	}
	return strings.Replace(artwork, "100x100bb", width, 1)
}
