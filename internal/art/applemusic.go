package art

import (
	"context"
	"net/url"
	"strings"

	"github.com/fmtracker/femme/internal/upstream"
)

type appleMusic struct {
	HTTP    *client
	BaseURL string
	Token   string
}

func newAppleMusic(c *client, baseURL, token string) *appleMusic {
	return &appleMusic{HTTP: c, BaseURL: baseURL, Token: strings.TrimSpace(token)}
}

func (s *appleMusic) Name() string { return "applemusic" }

type amResource struct {
	Attributes struct {
		Name       string `json:"name"`
		ArtistName string `json:"artistName"`
		Artwork    struct {
			URL string `json:"url"`
		} `json:"artwork"`
	} `json:"attributes"`
}

type amSearch struct {
	Results struct {
		Albums struct {
			Data []amResource `json:"data"`
		} `json:"albums"`
		Artists struct {
			Data []amResource `json:"data"`
		} `json:"artists"`
	} `json:"results"`
}

func (s *appleMusic) Fetch(ctx context.Context, q query) (*Image, error) {
	if s.Token == "" {
		return nil, errNoAccess
	}
	var typ, term string
	switch q.Kind {
	case kindAlbum:
		typ, term = "albums", q.Artist+" "+q.Album
	case kindArtist:
		typ, term = "artists", q.Artist
	default:
		return nil, upstream.ErrNotFound
	}
	u := s.BaseURL + "/v1/catalog/us/search?limit=5&types=" + typ + "&term=" + url.QueryEscape(strings.TrimSpace(term))
	var out amSearch
	if err := s.HTTP.getJSON(ctx, u, s.Token, &out); err != nil {
		return nil, err
	}

	var best amResource
	if q.Kind == kindAlbum {
		data := out.Results.Albums.Data
		if len(data) == 0 {
			return nil, upstream.ErrNotFound
		}
		best = pick(data,
			func(a amResource) bool {
				return same(a.Attributes.ArtistName, q.Artist) && same(a.Attributes.Name, q.Album)
			},
			func(a amResource) bool { return same(a.Attributes.ArtistName, q.Artist) },
		)
	} else {
		data := out.Results.Artists.Data
		if len(data) == 0 {
			return nil, upstream.ErrNotFound
		}
		best = pick(data, func(a amResource) bool { return same(a.Attributes.Name, q.Artist) })
	}
	return s.HTTP.image(ctx, s.Name(), amArtworkURL(best.Attributes.Artwork.URL, q.Size))
}

// amArtworkURL fills the {w}x{h} template in an Apple Music artwork URL.
func amArtworkURL(tmpl string, size Size) string {
	if strings.TrimSpace(tmpl) == "" {
		return ""
	}
	dim := "1200"
	switch size {
	case Small:
		dim = "200"
	case Medium:
		dim = "600"
	}
	return strings.NewReplacer("{w}", dim, "{h}", dim).Replace(tmpl)
}
