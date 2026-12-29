package art

import (
	"context"
	"errors"
	"net/url"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/upstream"
)

// tidalMaxQuery is how many characters Tidal takes.
const tidalMaxQuery = 256

type tidal struct {
	*appToken
	HTTP       *client
	APIBaseURL string
}

func newTidal(c *client, conf config.Config) *tidal {
	return &tidal{
		appToken:   newAppToken(c, conf.TidalAuthURL+"/v1/oauth2/token", conf.TidalClientID, conf.TidalClientSecret),
		HTTP:       c,
		APIBaseURL: conf.TidalAPIURL,
	}
}

func (s *tidal) Name() string { return "tidal" }

type tidalRefs struct {
	Data []struct {
		ID string `json:"id"`
	} `json:"data"`
}

// tidalItem is an album, an artist or an image, which has only some of these.
type tidalItem struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		Title     string      `json:"title"`
		Name      string      `json:"name"`
		MediaType string      `json:"mediaType"`
		Files     []tidalFile `json:"files"`
	} `json:"attributes"`
	Relationships struct {
		Albums     tidalRefs `json:"albums"`
		Artists    tidalRefs `json:"artists"`
		CoverArt   tidalRefs `json:"coverArt"`
		ProfileArt tidalRefs `json:"profileArt"`
	} `json:"relationships"`
}

type tidalFile struct {
	Href string `json:"href"`
	Meta struct {
		Width int `json:"width"`
	} `json:"meta"`
}

// tidalFound is what a search answers: the found ones in order, and apart from them what they refer to.
type tidalFound struct {
	Data     []tidalItem `json:"data"`
	Included []tidalItem `json:"included"`
}

func (f tidalFound) all(typ string, refs tidalRefs) []tidalItem {
	var items []tidalItem
	for _, ref := range refs.Data {
		for _, item := range f.Included {
			if item.Type == typ && item.ID == ref.ID {
				items = append(items, item)
			}
		}
	}
	return items
}

func (s *tidal) Fetch(ctx context.Context, q query) (*Image, error) {
	if !s.configured() {
		return nil, errNoAccess
	}
	term, include := q.Artist, "artists.profileArt"
	if q.Kind == kindAlbum {
		term, include = q.Artist+" "+q.Album, "albums.artists,albums.coverArt"
	}
	if characters := []rune(term); len(characters) > tidalMaxQuery {
		term = string(characters[:tidalMaxQuery])
	}
	token, err := s.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	var found tidalFound
	u := s.APIBaseURL + "/searchResults?countryCode=US&include=" + include + "&" + url.QueryEscape("filter[query]") + "=" + url.QueryEscape(term)
	if err := s.HTTP.getJSON(ctx, u, token, &found); err != nil {
		if errors.Is(err, errUnauthorized) {
			s.resetToken(token, err) // expired or revoked; refresh after a pause
		}
		return nil, err
	}
	if len(found.Data) == 0 {
		return nil, upstream.ErrNotFound
	}

	refs := found.Data[0].Relationships
	items := found.all("artists", refs.Artists)
	art := func(item tidalItem) tidalRefs { return item.Relationships.ProfileArt }
	names := func(item tidalItem) ([]string, string) { return []string{item.Attributes.Name}, "" }
	if q.Kind == kindAlbum {
		items = found.all("albums", refs.Albums)
		art = func(item tidalItem) tidalRefs { return item.Relationships.CoverArt }
		names = func(item tidalItem) (artists []string, title string) {
			for _, artist := range found.all("artists", item.Relationships.Artists) {
				artists = append(artists, artist.Attributes.Name)
			}
			return artists, item.Attributes.Title
		}
	}
	item, guess, err := best(items, q, names)
	if err != nil {
		return nil, err
	}
	image, err := s.HTTP.image(ctx, s.Name(), tidalImageURL(found.all("artworks", art(item)), q.Size))
	if err != nil {
		return nil, err
	}
	image.Guess = guess
	return image, nil
}

// tidalImageURL is the smallest file that is large enough, or else the largest. Some covers are videos.
func tidalImageURL(artworks []tidalItem, size Size) string {
	wanted := 1200
	switch size {
	case Small:
		wanted = 160
	case Medium:
		wanted = 480
	}
	for _, artwork := range artworks {
		if artwork.Attributes.MediaType != "IMAGE" || len(artwork.Attributes.Files) == 0 {
			continue
		}
		best := artwork.Attributes.Files[0]
		for _, file := range artwork.Attributes.Files[1:] {
			width, now := file.Meta.Width, best.Meta.Width
			if (now < wanted && width > now) || (width >= wanted && width < now) {
				best = file
			}
		}
		return best.Href
	}
	return ""
}
