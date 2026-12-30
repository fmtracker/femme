package imports

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/scrobbles"
)

const (
	// maxEntries is per file. Millions of rows of a few bytes would fill the memory.
	maxEntries = 500_000

	// slack: two services rarely agree on the second a play started. The same track cannot count twice
	// within 30 seconds, so a play this close to another of the same track is the same one.
	slack = 29

	// undated: Last.fm gives plays without a known date this time, each repeat of a track one second
	// later. They are different plays, so no slack for that day.
	undated = 1_108_290_000
)

var (
	errUnusable       = errors.New("unusable entry")
	errNotAnImport    = errors.New("not an import")
	errTooManyEntries = errors.New("too many entries")
	errSyntax         = errors.New("syntax error")
)

// entry is one thing to import: exactly one of the fields. The parts store it as {"play":{...}}.
type entry struct {
	Play       *play       `json:"play"`
	Love       *love       `json:"love"`
	Correction *correction `json:"correction"`
	Cover      *cover      `json:"cover"`
}

// play is a catalog.Submission with names for its fields.
type play struct {
	Artist        string       `json:"artist"`
	Title         string       `json:"title"`
	Album         *string      `json:"album"`
	AlbumArtist   *string      `json:"album_artist"`
	RecordingMbid *string      `json:"recording_mbid"`
	ListenedAt    int64        `json:"listened_at"`
	DurationMs    *int32       `json:"duration_ms"`
	PlayedMs      *int32       `json:"played_ms"`
	Client        *string      `json:"client"`
	Rule          catalog.Rule `json:"rule"`
	SlackS        int32        `json:"slack_s"`
	SlackAfterS   *int32       `json:"slack_after_s"`
}

type love struct {
	Kind    catalog.Kind     `json:"kind"`
	Name    corrections.Name `json:"name"`
	LovedAt *int64           `json:"loved_at"`
}

type correction struct {
	Kind catalog.Kind     `json:"kind"`
	From corrections.Name `json:"from"`
	To   corrections.Name `json:"to"`
}

type cover struct {
	Name  corrections.Name `json:"name"`
	Image string           `json:"image"`
}

// MarshalJSONTo writes only the field that is set.
func (e entry) MarshalJSONTo(out *jsontext.Encoder) error {
	name, value := "play", any(e.Play)
	switch {
	case e.Love != nil:
		name, value = "love", e.Love
	case e.Correction != nil:
		name, value = "correction", e.Correction
	case e.Cover != nil:
		name, value = "cover", e.Cover
	}
	for _, token := range []jsontext.Token{jsontext.BeginObject, jsontext.String(name)} {
		if err := out.WriteToken(token); err != nil {
			return err
		}
	}
	if err := json.MarshalEncode(out, value); err != nil {
		return err
	}
	return out.WriteToken(jsontext.EndObject)
}

// info is what ListenBrainz clients say about a listen.
type info struct {
	RecordingMbid    Loose[string] `json:"recording_mbid" femme:"optional"`
	DurationMs       Loose[int64]  `json:"duration_ms" femme:"optional"`
	Duration         Loose[int64]  `json:"duration" femme:"optional"`
	SubmissionClient Loose[string] `json:"submission_client" femme:"optional"`
}

// raw is one object of any format we read.
type raw struct {
	// Ours, and the plain form anyone can write.
	Type          *string           `json:"type"`
	Artist        *string           `json:"artist"`
	Title         *string           `json:"title"`
	Album         *string           `json:"album"`
	AlbumArtist   *string           `json:"album_artist"`
	RecordingMbid *string           `json:"recording_mbid"`
	ListenedAt    Loose[int64]      `json:"listened_at" femme:"optional"`
	DurationMs    Loose[int64]      `json:"duration_ms" femme:"optional"`
	PlayedMs      Loose[int64]      `json:"played_ms" femme:"optional"`
	Client        *string           `json:"client"`
	Kind          *string           `json:"kind"`
	LovedAt       Loose[int64]      `json:"loved_at" femme:"optional"`
	From          *corrections.Name `json:"from"`
	To            *corrections.Name `json:"to"`
	Image         *string           `json:"image"`
	// ListenBrainz
	TrackMetadata *struct {
		ArtistName     string      `json:"artist_name"`
		TrackName      string      `json:"track_name"`
		ReleaseName    *string     `json:"release_name"`
		AdditionalInfo Loose[info] `json:"additional_info" femme:"optional"`
	} `json:"track_metadata"`
	// Spotify's extended streaming history
	TS              *string      `json:"ts"`
	MsPlayed        Loose[int64] `json:"ms_played" femme:"optional"`
	MasterTrack     *string      `json:"master_metadata_track_name"`
	MasterArtist    *string      `json:"master_metadata_album_artist_name"`
	MasterAlbum     *string      `json:"master_metadata_album_album_name"`
	IsPrivateListen *bool        `json:"incognito_mode"`
}

// entry returns the zero entry for a line that holds nothing to import and is not a mistake either.
func (r *raw) entry() (entry, error) {
	if r.Type != nil {
		switch *r.Type {
		case "user", "picture", "shout", "follow", "playlist", "pin", "era":
			// Who someone is and knows stays with the account.
			return entry{}, nil
		case "scrobble":
			return r.play()
		case "love":
			kind, kindOK := r.itemKind()
			name, nameOK := r.name()
			if !kindOK || !nameOK {
				return entry{}, errUnusable
			}
			return entry{Love: &love{Kind: kind, Name: name, LovedAt: r.LovedAt.Value}}, nil
		case "correction":
			kind, ok := r.itemKind()
			if !ok || r.From == nil || r.To == nil {
				return entry{}, errUnusable
			}
			return entry{Correction: &correction{Kind: kind, From: *r.From, To: *r.To}}, nil
		case "cover":
			name, ok := r.name()
			if !ok || r.Image == nil {
				return entry{}, errUnusable
			}
			return entry{Cover: &cover{Name: name, Image: *r.Image}}, nil
		}
		return entry{}, errUnusable
	}
	if r.TrackMetadata != nil {
		return r.listenBrainz()
	}
	if r.TS != nil {
		return r.spotify()
	}
	return r.play()
}

func (r *raw) itemKind() (catalog.Kind, bool) {
	if r.Kind == nil || !slices.Contains(catalog.Kind("").Names(), *r.Kind) {
		return "", false
	}
	return catalog.Kind(*r.Kind), true
}

func (r *raw) name() (corrections.Name, bool) {
	if r.Artist == nil {
		return corrections.Name{}, false
	}
	name := corrections.Name{Artist: *r.Artist}
	if r.Title != nil {
		name.Title = *r.Title
	}
	return name, true
}

func (r *raw) play() (entry, error) {
	if r.Artist == nil || r.Title == nil || r.ListenedAt.Value == nil {
		return entry{}, errUnusable
	}
	return entry{Play: &play{
		Artist: *r.Artist, Title: *r.Title, Album: r.Album, AlbumArtist: r.AlbumArtist, RecordingMbid: r.RecordingMbid,
		ListenedAt: *r.ListenedAt.Value, DurationMs: scrobbles.ValidDuration(r.DurationMs.Value),
		PlayedMs: scrobbles.ValidDuration(r.PlayedMs.Value), Client: r.Client, Rule: catalog.RuleClient,
	}}, nil
}

func (r *raw) listenBrainz() (entry, error) {
	if r.ListenedAt.Value == nil {
		return entry{}, errUnusable
	}
	metadata := r.TrackMetadata
	var about info
	if metadata.AdditionalInfo.Value != nil {
		about = *metadata.AdditionalInfo.Value
	}
	duration := about.DurationMs.Value
	if duration == nil && about.Duration.Value != nil {
		ms := *about.Duration.Value * 1000 // fits: Loose stops at 1e15
		duration = &ms
	}
	return entry{Play: &play{
		Artist: metadata.ArtistName, Title: metadata.TrackName, Album: metadata.ReleaseName, RecordingMbid: about.RecordingMbid.Value,
		ListenedAt: *r.ListenedAt.Value, DurationMs: scrobbles.ValidDuration(duration), Client: about.SubmissionClient.Value,
		Rule: catalog.RuleClient, SlackS: slack,
	}}, nil
}

func (r *raw) spotify() (entry, error) {
	// Spotify lists every start; it counts a play after 30 seconds. Podcasts have no track name.
	playedMs := r.MsPlayed.Value
	if playedMs == nil || *playedMs < 30_000 {
		return entry{}, errUnusable
	}
	// A private session was not meant for a public profile.
	if r.IsPrivateListen != nil && *r.IsPrivateListen {
		return entry{}, errUnusable
	}
	ended, ok := UtcSeconds(*r.TS)
	if !ok || r.MasterArtist == nil || r.MasterTrack == nil {
		return entry{}, errUnusable
	}
	client := "Spotify"
	return entry{Play: &play{
		Artist: *r.MasterArtist, Title: *r.MasterTrack, Album: r.MasterAlbum, ListenedAt: ended - *playedMs/1000,
		PlayedMs: scrobbles.ValidDuration(playedMs), Client: &client, Rule: catalog.RuleClient, SlackS: slack,
	}}, nil
}

type lastfmArtist struct {
	Text Loose[string] `json:"#text" femme:"optional"`
	Name Loose[string] `json:"name" femme:"optional"`
}

type lastfmAlbum struct {
	Text Loose[string] `json:"#text" femme:"optional"`
}

type lastfmDate struct {
	Uts Loose[string] `json:"uts" femme:"optional"`
}

// lastfmTrack is a track in the JSON that lastfm.ghan.nl and mainstream.ghan.nl write.
type lastfmTrack struct {
	Name   Loose[string]       `json:"name" femme:"optional"`
	Artist Loose[lastfmArtist] `json:"artist" femme:"optional"`
	Album  Loose[lastfmAlbum]  `json:"album" femme:"optional"`
	Date   Loose[lastfmDate]   `json:"date" femme:"optional"`
}

func (t *lastfmTrack) entry() (entry, error) {
	if t.Artist.Value == nil {
		return entry{}, errUnusable
	}
	artist := t.Artist.Value.Text.Value
	if artist == nil {
		artist = t.Artist.Value.Name.Value
	}
	if artist == nil || t.Name.Value == nil {
		return entry{}, errUnusable
	}
	var at *int64
	if t.Date.Value != nil && t.Date.Value.Uts.Value != nil {
		uts, ok := compat.ParseInt(*t.Date.Value.Uts.Value, 64)
		if !ok {
			return entry{}, errUnusable
		}
		at = &uts
	}
	// Only loved tracks come without the field.
	if t.Album.Value == nil {
		return entry{Love: &love{Kind: catalog.Tracks, Name: corrections.Name{Artist: *artist, Title: *t.Name.Value}, LovedAt: at}}, nil
	}
	if at == nil {
		return entry{}, nil // Without a time it is playing right now.
	}
	return lastfmPlay(*artist, *t.Name.Value, t.Album.Value.Text.Value, *at, slack), nil
}

func isUndated(at int64) bool { return at >= undated && at < undated+daySeconds }

func lastfmPlay(artist, title string, album *string, at int64, slackS int32) entry {
	if isUndated(at) {
		slackS = 0
	}
	if album != nil {
		own := *album // the caller reads the next row into the same place
		album = &own
	}
	return entry{Play: &play{Artist: artist, Title: title, Album: album, ListenedAt: at, Rule: catalog.RuleClient, SlackS: slackS}}
}

type parsed struct {
	entries []entry
	ignored int32
}

// parse reads a JSON array, one JSON object per line, or CSV. The error is errNotAnImport or
// errTooManyEntries.
func parse(file []byte) (parsed, error) {
	var p parsed
	text := bytes.Trim(bytes.TrimPrefix(file, []byte("\xef\xbb\xbf")), " \t\r\n")
	if bytes.HasPrefix(text, []byte("[")) {
		if err := p.parseArray(text); errors.Is(err, errTooManyEntries) {
			return parsed{}, err
		} else if err != nil {
			p = parsed{}
		}
	} else if bytes.HasPrefix(text, []byte("{")) {
		for line := range bytes.FieldsFuncSeq(text, func(r rune) bool { return r == '\r' || r == '\n' }) {
			var r raw
			if compat.Unmarshal(line, &r) != nil {
				p.ignored++
				continue
			}
			if err := p.collect(r.entry()); err != nil {
				return parsed{}, err
			}
		}
	}
	// An artist's name can start with a bracket too, so this comes last.
	if len(p.entries) == 0 {
		p = parsed{}
		if err := p.parseCSV(string(text)); err != nil {
			return parsed{}, err
		}
	}
	if len(p.entries) == 0 {
		return parsed{}, errNotAnImport
	}
	return p, nil
}

func (p *parsed) collect(found entry, err error) error {
	if err != nil {
		p.ignored++
		return nil
	}
	if found == (entry{}) {
		return nil
	}
	if len(p.entries) == maxEntries {
		return errTooManyEntries
	}
	p.entries = append(p.entries, found)
	return nil
}

// parseArray stops at the closing bracket, whatever follows it.
func (p *parsed) parseArray(text []byte) error {
	pages, err := hasPages(text)
	if err != nil {
		return err
	}
	d := compat.NewDecoder(text)
	if _, err := d.ReadToken(); err != nil { // the opening bracket
		return err
	}
	for d.PeekKind() != ']' {
		if pages {
			if err := p.parsePage(text, d); err != nil {
				return err
			}
			continue
		}
		var r raw
		if err := compat.Decode(d, &r); err != nil {
			return err
		}
		if err := p.collect(r.entry()); err != nil {
			return err
		}
	}
	return nil
}

// hasPages reports whether the array holds pages from Last.fm: lists of tracks, objects around such
// a list, or the track itself when a page has only one.
func hasPages(text []byte) (bool, error) {
	d := compat.NewDecoder(text)
	if _, err := d.ReadToken(); err != nil { // the opening bracket
		return false, err
	}
	first, err := d.ReadToken()
	if err != nil {
		return false, err
	}
	if first.Kind() != '{' {
		return first.Kind() == '[', nil
	}
	for {
		token, err := d.ReadToken()
		if err != nil {
			return false, err
		}
		if token.Kind() != '"' {
			return false, nil
		}
		key := token.String()
		value := d.PeekKind()
		if key == "track" && (value == '[' || value == '{') {
			return true, nil
		}
		if key == "artist" {
			return value == '{', nil
		}
		if err := d.SkipValue(); err != nil {
			return false, err
		}
	}
}

func (p *parsed) parsePage(text []byte, d *jsontext.Decoder) error {
	if d.PeekKind() == '[' {
		return p.parseTracks(d)
	}
	token, err := d.ReadToken()
	if err != nil {
		return err
	}
	if token.Kind() != '{' {
		return errSyntax
	}
	start := d.InputOffset() - 1
	isPage := false
	for {
		token, err := d.ReadToken()
		if err != nil {
			return err
		}
		if token.Kind() == '}' {
			break
		}
		if token.String() == "track" {
			isPage = true
			err = p.parseTracks(d)
		} else {
			err = d.SkipValue()
		}
		if err != nil {
			return err
		}
	}
	if isPage {
		return nil
	}
	var track lastfmTrack
	if err := compat.Unmarshal(text[start:d.InputOffset()], &track); err != nil {
		return err
	}
	return p.collect(track.entry())
}

// parseTracks reads a list. Last.fm writes a list of one as the track itself.
func (p *parsed) parseTracks(d *jsontext.Decoder) error {
	list := d.PeekKind() == '['
	if list {
		if _, err := d.ReadToken(); err != nil {
			return err
		}
	}
	for !list || d.PeekKind() != ']' {
		var track lastfmTrack
		if err := compat.Decode(d, &track); err != nil {
			return err
		}
		if err := p.collect(track.entry()); err != nil {
			return err
		}
		if !list {
			return nil
		}
	}
	_, err := d.ReadToken()
	return err
}
