package art

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/upstream"
)

type spotify struct {
	*appToken
	HTTP       *client
	APIBaseURL string

	// Budget for searches. Going over Spotify's unpublished limit can bring a ban
	// of about a day. One search a second did within half an hour, and one every 10 seconds
	// after about 600 in four hours.
	budget *budget
	day    window
	count  searchCount
	// One search has the images of every size.
	found images

	stateFile string
	saving    sync.Mutex
}

const (
	spotifyPerSec = 0.1
	spotifyBurst  = 10
	// A guess, to adjust by what the log says.
	spotifyPerDay = 200
)

// newSpotify keeps what Spotify answered in the state file of the config, or only in memory without one.
func newSpotify(c *client, conf config.Config) *spotify {
	s := &spotify{
		appToken:   newAppToken(c, conf.SpotifyAuthURL+"/api/token", conf.SpotifyClientID, conf.SpotifyClientSecret),
		HTTP:       c,
		APIBaseURL: conf.SpotifyAPIURL,
		// shortcut: counted per process, move it to the database when serve runs more than once.
		budget: newBudget(spotifyPerSec, spotifyBurst),
		day:    window{max: spotifyPerDay, period: 24 * time.Hour},
	}
	if conf.SpotifyState != "" {
		s.load(conf.SpotifyState)
	}
	return s
}

func (s *spotify) apiHost() string {
	base, err := url.Parse(s.APIBaseURL)
	if err != nil {
		return ""
	}
	return base.Host
}

func (s *spotify) Name() string { return "spotify" }

type spotifyImage struct {
	URL string `json:"url"`
}

type spotifyItem struct {
	Name    string         `json:"name"`
	Images  []spotifyImage `json:"images"`
	Artists []struct {
		Name string `json:"name"`
	} `json:"artists"`
}

type spotifySearch struct {
	Albums struct {
		Items []spotifyItem `json:"items"`
	} `json:"albums"`
	Artists struct {
		Items []spotifyItem `json:"items"`
	} `json:"artists"`
}

// connected has the covers that came with the plays of connected accounts, which cost no search.
type connected struct{ HTTP *client }

func (connected) Name() string { return "spotify" }

func (s connected) Fetch(ctx context.Context, q query) (*Image, error) {
	if len(q.Known) == 0 {
		return nil, errNoAccess
	}
	return s.HTTP.image(ctx, s.Name(), spotifyImageURL(q.Known, q.Size))
}

func (s *spotify) Fetch(ctx context.Context, q query) (*Image, error) {
	if !s.configured() {
		return nil, errNoAccess
	}
	key := strings.ToLower(string(q.Kind) + "\x00" + q.Artist + "\x00" + q.Album)
	found, ok := s.found.get(key)
	if !ok {
		var err error
		found, err = s.search(ctx, q, key)
		if err != nil {
			return nil, err
		}
	}
	a, err := s.HTTP.image(ctx, s.Name(), spotifyImageURL(found, q.Size))
	if len(found) > 0 && errors.Is(err, upstream.ErrNotFound) {
		s.found.drop(key) // the image is gone, so the next request searches again
	}
	return a, err
}

// search returns the images of the best match, which may have none, and remembers them as key.
func (s *spotify) search(ctx context.Context, q query, key string) ([]spotifyImage, error) {
	if s.HTTP.resting(s.apiHost()) {
		return nil, fmt.Errorf("spotify: %w", errResting)
	}
	var typ, term string
	switch q.Kind {
	case kindAlbum:
		typ, term = "album", "album:"+q.Album+" artist:"+q.Artist
	case kindArtist:
		typ, term = "artist", q.Artist
	default:
		return nil, upstream.ErrNotFound
	}
	// Before the budget, so that rejected credentials do not use up the day.
	token, err := s.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	allowed := s.budget.take() && s.day.take(now)
	s.count.add(now, allowed)
	if !allowed {
		return nil, fmt.Errorf("spotify: over local request budget: %w", errResting)
	}
	defer s.save()
	u := s.APIBaseURL + "/v1/search?limit=5&type=" + typ + "&q=" + url.QueryEscape(strings.TrimSpace(term))
	var out spotifySearch
	if err := s.HTTP.getJSON(ctx, u, token, &out); err != nil {
		if errors.Is(err, errUnauthorized) {
			s.resetToken(token, err) // expired or revoked; refresh after a pause
		}
		return nil, err
	}

	items := out.Artists.Items
	names := func(a spotifyItem) ([]string, string) { return []string{a.Name}, "" }
	if q.Kind == kindAlbum {
		items, names = out.Albums.Items, spotifyItem.names
	}
	// Without one, that there are no images is remembered.
	found, _, _ := best(items, q, names)
	s.found.set(key, found.Images)
	return found.Images, nil
}

func (it spotifyItem) names() (artists []string, title string) {
	for _, a := range it.Artists {
		artists = append(artists, a.Name)
	}
	return artists, it.Name
}

// spotifyImageURL picks from images, which Spotify orders largest first.
func spotifyImageURL(images []spotifyImage, size Size) string {
	if len(images) == 0 {
		return ""
	}
	switch size {
	case Small:
		return images[len(images)-1].URL
	case Medium:
		return images[len(images)/2].URL
	default:
		return images[0].URL
	}
}
