package enrich

import (
	"context"
	"strings"

	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/upstream"
)

// wanted is the track we are looking for: names or their match keys, depending on the function.
type wanted struct {
	title, artist string
	album         *string
	durationMs    *int32
}

// candidate is one search result, its names already reduced to match keys.
type candidate struct {
	title, credit, firstArtist       string
	albums                           []string
	durationMs                       *int64
	disambiguation, firstReleaseDate string
	score                            int64
}

// pickRecording returns the best candidate with exactly our title and artist, or -1. In order: on our
// album, within 5 s of our duration, no disambiguation, released first, scored highest. The top search
// hit is often a live take.
func pickRecording(want wanted, candidates []candidate) int {
	best := -1
	for i, one := range candidates {
		if one.title != want.title || one.credit != want.artist && one.firstArtist != want.artist {
			continue
		}
		if best < 0 || better(want, one, candidates[best]) {
			best = i
		}
	}
	return best
}

func better(want wanted, a, b candidate) bool {
	if onOurs := onAlbum(want, a); onOurs != onAlbum(want, b) {
		return onOurs
	}
	if isClose := closeDuration(want, a); isClose != closeDuration(want, b) {
		return isClose
	}
	if isPlain := a.disambiguation == ""; isPlain != (b.disambiguation == "") {
		return isPlain
	}
	if a.firstReleaseDate != b.firstReleaseDate {
		if a.firstReleaseDate == "" || b.firstReleaseDate == "" {
			return b.firstReleaseDate == ""
		}
		// ISO dates, so text order is time order.
		return a.firstReleaseDate < b.firstReleaseDate
	}
	return a.score > b.score
}

func onAlbum(want wanted, one candidate) bool {
	if want.album == nil {
		return false
	}
	for _, title := range one.albums {
		if title == *want.album {
			return true
		}
	}
	return false
}

func closeDuration(want wanted, one candidate) bool {
	theirs := scrobbles.ValidDuration(one.durationMs)
	if want.durationMs == nil || theirs == nil {
		return false
	}
	apart := int64(*theirs) - int64(*want.durationMs)
	return apart >= -5000 && apart <= 5000
}

// What MusicBrainz answers.
type (
	credit struct {
		Name       string `json:"name"`
		Joinphrase string `json:"joinphrase" femme:"optional"`
		Artist     struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artist"`
	}
	genre struct {
		Name  string `json:"name"`
		Count int64  `json:"count" femme:"optional"`
	}
	releaseGroup struct {
		ID               string  `json:"id"`
		Title            string  `json:"title"`
		FirstReleaseDate string  `json:"first-release-date" femme:"optional"`
		Genres           []genre `json:"genres" femme:"optional"`
	}
	release struct {
		Group *releaseGroup `json:"release-group"`
	}
	recording struct {
		ID               string    `json:"id"`
		Title            string    `json:"title"`
		Score            int64     `json:"score" femme:"optional"`
		Length           *int64    `json:"length"`
		Disambiguation   string    `json:"disambiguation" femme:"optional"`
		FirstReleaseDate string    `json:"first-release-date" femme:"optional"`
		ArtistCredit     []credit  `json:"artist-credit" femme:"optional"`
		Releases         []release `json:"releases" femme:"optional"`
		Genres           []genre   `json:"genres" femme:"optional"`
	}
	recordingSearch struct {
		Recordings []recording `json:"recordings" femme:"optional"`
	}
	artistInfo struct {
		ID      *string `json:"id"`
		Name    string  `json:"name" femme:"optional"`
		Aliases []struct {
			Name string `json:"name"`
		} `json:"aliases" femme:"optional"`
		Country *string `json:"country"`
		Area    *struct {
			Codes []string `json:"iso-3166-1-codes" femme:"optional"`
		} `json:"area"`
		Genres []genre `json:"genres" femme:"optional"`
	}
	genrePage struct {
		Count  uint64 `json:"genre-count" femme:"optional"`
		Genres []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"genres" femme:"optional"`
	}
	artistSearch struct {
		Artists []struct {
			ID      string  `json:"id"`
			Name    string  `json:"name"`
			Country *string `json:"country"`
			Tags    []genre `json:"tags" femme:"optional"`
		} `json:"artists" femme:"optional"`
	}
)

func (i artistInfo) countryCode() *string {
	code := i.Country
	if code == nil && i.Area != nil && len(i.Area.Codes) > 0 {
		code = &i.Area.Codes[0]
	}
	return twoLetters(code)
}

func twoLetters(code *string) *string {
	if code == nil || len(*code) != 2 {
		return nil
	}
	return code
}

// creditText is the artists as the recording names them together.
func creditText(r recording) string {
	var out strings.Builder
	for _, part := range r.ArtistCredit {
		out.WriteString(part.Name + part.Joinphrase)
	}
	return out.String()
}

// isOurs reports whether r has our title and one of its artists, or all together, is ours. This also
// knows the artists' own names, since a credit can use another. Match keys are computed by the database
// so that they agree with the catalog.
func isOurs(ctx context.Context, q *db.Queries, track db.EnrichDueTrackRow, r recording) (bool, error) {
	names := []string{track.Title, track.Artist, r.Title, creditText(r)}
	for _, part := range r.ArtistCredit {
		names = append(names, part.Name, part.Artist.Name)
	}
	keys, err := q.EnrichMatchKeys(ctx, names)
	if err != nil || keys[0] != keys[2] {
		return false, err
	}
	for _, key := range keys[3:] {
		if key == keys[1] {
			return true, nil
		}
	}
	return false, nil
}

// pickFrom is pickRecording for raw names and search results.
func pickFrom(ctx context.Context, q *db.Queries, want wanted, recordings []recording) (int, error) {
	// All names go to the database in one call: ours, then title, credit, first artist and albums of each result.
	names := []string{want.title, want.artist, ""}
	if want.album != nil {
		names[2] = *want.album
	}
	for _, r := range recordings {
		first := ""
		if len(r.ArtistCredit) > 0 {
			first = r.ArtistCredit[0].Name
		}
		names = append(names, r.Title, creditText(r), first)
		names = append(names, albumTitles(r)...)
	}
	keys, err := q.EnrichMatchKeys(ctx, names)
	if err != nil {
		return -1, err
	}
	want.title, want.artist = keys[0], keys[1]
	if want.album != nil {
		want.album = &keys[2]
	}
	candidates := make([]candidate, len(recordings))
	next := keys[3:]
	for i, r := range recordings {
		candidates[i] = candidate{
			title:            next[0],
			credit:           next[1],
			firstArtist:      next[2],
			albums:           next[3 : 3+len(r.Releases)],
			durationMs:       r.Length,
			disambiguation:   r.Disambiguation,
			firstReleaseDate: r.FirstReleaseDate,
			score:            r.Score,
		}
		next = next[3+len(r.Releases):]
	}
	return pickRecording(want, candidates), nil
}

// albumTitles has one title for each release, empty when it has none.
func albumTitles(r recording) []string {
	titles := make([]string, len(r.Releases))
	for i, one := range r.Releases {
		if one.Group != nil {
			titles[i] = one.Group.Title
		}
	}
	return titles
}

func year(date string) *int16 {
	if len(date) < 4 {
		return nil
	}
	n, ok := compat.ParseInt(date[:4], 16)
	if !ok || n <= 0 {
		return nil
	}
	return new(int16(n))
}

// phrase is a Lucene phrase field:"value".
func phrase(field, value string) string {
	return field + `:"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(value) + `"`
}

func searchPath(entity, query, limit string) string {
	return "/ws/2/" + entity + "?query=" + compat.Encode(query) + "&limit=" + limit + "&fmt=json"
}

const recordingIncludes = "?inc=artist-credits+releases+release-groups+genres&fmt=json"

// lookupPath is a lookup of id, which came from a client or the service and is checked before it
// enters a URL.
func lookupPath(entity, id, suffix string) (string, error) {
	if len(id) != 36 {
		return "", upstream.ErrBadResponse
	}
	for i := range len(id) {
		if !compat.IsHex(id[i]) && id[i] != '-' {
			return "", upstream.ErrBadResponse
		}
	}
	return "/ws/2/" + entity + "/" + id + suffix, nil
}
