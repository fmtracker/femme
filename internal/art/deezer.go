package art

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/fmtracker/femme/internal/upstream"
)

type deezer struct {
	HTTP    *client
	BaseURL string
}

func newDeezer(c *client, baseURL string) *deezer { return &deezer{HTTP: c, BaseURL: baseURL} }

func (s *deezer) Name() string { return "deezer" }

type deezerAlbum struct {
	Title       string       `json:"title"`
	Cover       string       `json:"cover"`
	CoverSmall  string       `json:"cover_small"`
	CoverMedium string       `json:"cover_medium"`
	CoverBig    string       `json:"cover_big"`
	CoverXL     string       `json:"cover_xl"`
	Artist      deezerArtist `json:"artist"`
}

type deezerArtist struct {
	Name          string `json:"name"`
	Picture       string `json:"picture"`
	PictureSmall  string `json:"picture_small"`
	PictureMedium string `json:"picture_medium"`
	PictureBig    string `json:"picture_big"`
	PictureXL     string `json:"picture_xl"`
}

func (s *deezer) Fetch(ctx context.Context, q query) (*Image, error) {
	switch q.Kind {
	case kindAlbum:
		var out struct {
			Data []deezerAlbum `json:"data"`
		}
		if err := s.search(ctx, "album", q.Artist+" "+q.Album, &out); err != nil {
			return nil, err
		}
		if len(out.Data) == 0 {
			return nil, upstream.ErrNotFound
		}
		a := pick(out.Data,
			func(a deezerAlbum) bool { return same(a.Artist.Name, q.Artist) && same(a.Title, q.Album) },
			func(a deezerAlbum) bool { return alike(a.Artist.Name, q.Artist) && alike(a.Title, q.Album) },
			func(a deezerAlbum) bool { return same(a.Artist.Name, q.Artist) },
		)
		known := (same(a.Artist.Name, q.Artist) || alike(a.Artist.Name, q.Artist)) && (same(a.Title, q.Album) || alike(a.Title, q.Album))
		return s.image(ctx, known, deezerImageURL(q.Size, a.Cover, a.CoverSmall, a.CoverMedium, a.CoverBig, a.CoverXL))
	case kindArtist:
		var out struct {
			Data []deezerArtist `json:"data"`
		}
		if err := s.search(ctx, "artist", q.Artist, &out); err != nil {
			return nil, err
		}
		if len(out.Data) == 0 {
			return nil, upstream.ErrNotFound
		}
		a := pick(out.Data,
			func(a deezerArtist) bool { return same(a.Name, q.Artist) },
			func(a deezerArtist) bool { return alike(a.Name, q.Artist) },
		)
		known := same(a.Name, q.Artist) || alike(a.Name, q.Artist)
		return s.image(ctx, known, deezerImageURL(q.Size, a.Picture, a.PictureSmall, a.PictureMedium, a.PictureBig, a.PictureXL))
	default:
		return nil, upstream.ErrNotFound
	}
}

// image fetches what the search came up with, which is a guess unless the names match.
func (s *deezer) image(ctx context.Context, known bool, url string) (*Image, error) {
	a, err := s.HTTP.image(ctx, s.Name(), url)
	if err != nil {
		return nil, err
	}
	a.Guess = !known
	return a, nil
}

// deezerQuota is the error for more than 50 requests in 5 seconds.
const deezerQuota = 4

func (s *deezer) search(ctx context.Context, typ, term string, out any) error {
	u := s.BaseURL + "/search/" + typ + "?limit=5&q=" + url.QueryEscape(strings.TrimSpace(term))
	var body json.RawMessage
	if err := s.HTTP.getJSON(ctx, u, "", &body); err != nil {
		return err
	}
	// Deezer sends errors with status 200.
	var failed struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &failed) == nil && failed.Error.Code != 0 {
		if failed.Error.Code == deezerQuota {
			if base, err := url.Parse(s.BaseURL); err == nil {
				s.HTTP.rest(base.Host, 5*time.Second)
			}
			return fmt.Errorf("deezer: %w", errResting)
		}
		return fmt.Errorf("deezer: error %d: %s", failed.Error.Code, failed.Error.Message)
	}
	return json.Unmarshal(body, out)
}

// deezerImageURL prefers the requested size and falls back to the nearest one.
func deezerImageURL(size Size, base, small, medium, big, xl string) string {
	switch size {
	case Small:
		return firstNonEmpty(small, base, medium, big, xl)
	case Medium:
		return firstNonEmpty(medium, big, base, xl, small)
	default:
		return firstNonEmpty(xl, big, medium, base, small)
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
