package connections

import (
	"slices"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/imports"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/upstream"
)

type account struct {
	id, name string
	url      *string
}

func parseAccount(service Service, body []byte) (account, error) {
	switch service {
	case Spotify:
		var me struct {
			ID           string  `json:"id"`
			DisplayName  *string `json:"display_name"`
			ExternalURLs struct {
				Spotify *string `json:"spotify"`
			} `json:"external_urls" femme:"optional"`
		}
		if err := parse(body, &me); err != nil {
			return account{}, err
		}
		if me.DisplayName == nil {
			me.DisplayName = &me.ID
		}
		return account{id: me.ID, name: *me.DisplayName, url: me.ExternalURLs.Spotify}, nil
	}
	panic("connections: unknown service " + string(service))
}

const (
	// leastSeconds: no service counts a play shorter than this, so nothing that begins closer to its end
	// is the same play.
	leastSeconds = 30
	// clockSeconds is how far the clocks of a service and of another scrobbler may be apart.
	clockSeconds = 10
)

// parsePlays returns the plays of one answer, and when the last of them ended in Unix seconds. before
// is when the last play that was read ended.
func parsePlays(service Service, body []byte, before *int64) ([]catalog.Submission, *int64, error) {
	switch service {
	case Spotify:
		return parseSpotify(body, before)
	}
	panic("connections: unknown service " + string(service))
}

// cover is what an answer with plays says about an album.
type cover struct {
	artist, title string
	images        []string // addresses, largest first
}

// parseCovers returns the covers in an answer that parsePlays reads, each album once.
func parseCovers(service Service, body []byte) ([]cover, error) {
	switch service {
	case Spotify:
		var page spotifyPage
		if err := parse(body, &page); err != nil {
			return nil, err
		}
		var covers []cover
		for _, item := range page.Items {
			if item.Track == nil || item.Track.Album == nil || item.Track.Album.Images == nil || len(*item.Track.Album.Images) == 0 {
				continue
			}
			album := item.Track.Album
			artists := album.Artists
			if len(artists) == 0 {
				artists = item.Track.Artists
			}
			if len(artists) == 0 || slices.ContainsFunc(covers, func(c cover) bool { return c.artist == artists[0].Name && c.title == album.Name }) {
				continue
			}
			one := cover{artist: artists[0].Name, title: album.Name}
			for _, image := range *album.Images {
				one.images = append(one.images, image.URL)
			}
			covers = append(covers, one)
		}
		return covers, nil
	}
	panic("connections: unknown service " + string(service))
}

type named struct {
	Name string `json:"name"`
}

type spotifyPage struct {
	Items []struct {
		PlayedAt string `json:"played_at"`
		Track    *struct {
			Name       string  `json:"name"`
			DurationMS int64   `json:"duration_ms"`
			Artists    []named `json:"artists" femme:"optional"`
			Album      *struct {
				Name    string  `json:"name"`
				Artists []named `json:"artists" femme:"optional"`
				// A pointer, so that a play is not lost when this is null.
				Images *[]struct {
					URL string `json:"url"`
				} `json:"images"`
			} `json:"album"`
		} `json:"track"`
	} `json:"items"`
}

func parseSpotify(body []byte, before *int64) ([]catalog.Submission, *int64, error) {
	var page spotifyPage
	if err := parse(body, &page); err != nil {
		return nil, nil, err
	}
	var last *int64
	ends := make([]int64, len(page.Items))
	for i, item := range page.Items {
		ended, ok := imports.UtcSeconds(item.PlayedAt)
		if !ok {
			return nil, nil, upstream.ErrBadResponse
		}
		ends[i] = ended
		if last == nil || ended > *last {
			last = &ended
		}
	}
	var items []catalog.Submission
	for i, item := range page.Items {
		track, ended := item.Track, ends[i]
		if track == nil || len(track.Artists) == 0 {
			continue
		}
		duration := scrobbles.ValidDuration(&track.DurationMS)
		var seconds int64
		if duration != nil {
			seconds = int64(*duration) / 1000
		}
		var previous *int64
		if before != nil && *before < ended {
			previous = before
		}
		for _, end := range ends {
			if end < ended && (previous == nil || end > *previous) {
				previous = &end
			}
		}
		// Only the end is known. A track that was skipped began later than its length says, but not
		// before the one before it ended.
		began, room := ended-seconds, seconds
		if previous != nil {
			began = max(began, *previous)
			room = min(began-*previous, seconds) + clockSeconds
		}
		lasted := ended - began // at most seconds
		play := catalog.Submission{
			Artist:     track.Artists[0].Name,
			Title:      track.Name,
			ListenedAt: began,
			DurationMs: duration,
			Client:     new("Spotify"),
			Rule:       catalog.RuleClient,
			// Another scrobbler may have told us about it. Less than the track, which may be on repeat,
			// and more after than before, as it may have been skipped.
			SlackS:      int32(min(seconds/2, room)),
			SlackAfterS: new(int32(lasted - min(leastSeconds, lasted/2))),
		}
		if lasted < seconds {
			play.PlayedMs = new(int32(lasted * 1000))
		}
		if track.Album != nil {
			play.Album = &track.Album.Name
			if len(track.Album.Artists) > 0 {
				play.AlbumArtist = &track.Album.Artists[0].Name
			}
		}
		items = append(items, play)
	}
	return items, last, nil
}
