// Package settings holds what owners change while femme runs. The database has only what differs
// from the defaults.
package settings

import (
	"context"
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/config"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/text"
)

// Values are the switches and limits. Every process keeps a copy, as most requests need one.
type Values struct {
	SignUps, Shouts, Playlists, Imports, Connections, Pictures, Apps bool

	// AnonRate and KeyRate are the reads per minute from one address without a token, and with an
	// API key; 0 is no limit.
	AnonRate, KeyRate    uint32
	RegistrationsPerHour uint32
	// LoginFailures are those one client address may make across all usernames in 15 minutes.
	LoginFailures uint32
	RenamesPerDay uint32
	// PicturesPerHour is limited because a replaced image keeps its space until the database cleans up.
	PicturesPerHour       uint32
	PictureBytes          uint32
	AboutLength           uint32
	ShoutLength           uint32
	ShoutsPerHour         uint32
	Following             uint32
	FollowsPerHour        uint32
	PlaylistsPerUser      uint32
	PlaylistTracks        uint32
	PlaylistMembers       uint32
	AppsPerUser           uint32
	CorrectionsPerUser    uint32
	CoversPerHour         uint32
	CoversBytes           uint32
	ImportsWaiting        uint32
	StreamsPerAddress     uint32
	MusicbrainzIntervalMS uint32
	// ConnectionBusySeconds is how often a service that is being listened to is asked; others rarely.
	ConnectionBusySeconds  uint32
	ConnectionQuietSeconds uint32
}

// Defaults are the values without anything from the database.
func Defaults(c config.Config) Values {
	return Values{
		SignUps: true, Shouts: true, Playlists: true, Imports: true, Connections: true, Pictures: true, Apps: true,
		AnonRate: c.AnonRate, KeyRate: c.KeyRate, RegistrationsPerHour: 5, LoginFailures: 50, RenamesPerDay: 5,
		// A picture has to stay below what a request can hold, or the client gets no proper answer.
		PicturesPerHour: 60, PictureBytes: 2_000_000, AboutLength: 10_000, ShoutLength: 1000, ShoutsPerHour: 30,
		Following: 2000, FollowsPerHour: 200, PlaylistsPerUser: 200, PlaylistTracks: 1000, PlaylistMembers: 50,
		AppsPerUser: 10, CorrectionsPerUser: 1000, CoversPerHour: 500, CoversBytes: 100 * 1024 * 1024,
		ImportsWaiting: 5, StreamsPerAddress: 20, MusicbrainzIntervalMS: c.MBMinIntervalMS,
		ConnectionBusySeconds: 3 * 60, ConnectionQuietSeconds: 15 * 60,
	}
}

type toggle struct {
	key   string
	field func(*Values) *bool
}

var toggles = []toggle{
	{"sign_ups", func(v *Values) *bool { return &v.SignUps }},
	{"shouts", func(v *Values) *bool { return &v.Shouts }},
	{"playlists", func(v *Values) *bool { return &v.Playlists }},
	{"imports", func(v *Values) *bool { return &v.Imports }},
	{"connections", func(v *Values) *bool { return &v.Connections }},
	{"pictures", func(v *Values) *bool { return &v.Pictures }},
	{"apps", func(v *Values) *bool { return &v.Apps }},
}

type limit struct {
	key         string
	field       func(*Values) *uint32
	least, most uint32
}

// limits all fit an int of the database.
var limits = []limit{
	{"anon_rate", func(v *Values) *uint32 { return &v.AnonRate }, 0, 100_000},
	{"key_rate", func(v *Values) *uint32 { return &v.KeyRate }, 0, 100_000},
	{"registrations_per_hour", func(v *Values) *uint32 { return &v.RegistrationsPerHour }, 1, 10_000},
	{"login_failures", func(v *Values) *uint32 { return &v.LoginFailures }, 10, 10_000},
	{"renames_per_day", func(v *Values) *uint32 { return &v.RenamesPerDay }, 0, 1000},
	{"pictures_per_hour", func(v *Values) *uint32 { return &v.PicturesPerHour }, 1, 10_000},
	{"picture_bytes", func(v *Values) *uint32 { return &v.PictureBytes }, 64 * 1024, 2 * 1024 * 1024}, // the server takes bodies of 2 MB
	{"about_length", func(v *Values) *uint32 { return &v.AboutLength }, 0, 100_000},
	{"shout_length", func(v *Values) *uint32 { return &v.ShoutLength }, 1, 10_000},
	{"shouts_per_hour", func(v *Values) *uint32 { return &v.ShoutsPerHour }, 1, 10_000},
	{"following", func(v *Values) *uint32 { return &v.Following }, 0, 100_000},
	{"follows_per_hour", func(v *Values) *uint32 { return &v.FollowsPerHour }, 1, 100_000},
	{"playlists_per_user", func(v *Values) *uint32 { return &v.PlaylistsPerUser }, 0, 10_000},
	{"playlist_tracks", func(v *Values) *uint32 { return &v.PlaylistTracks }, 1, 10_000},
	{"playlist_members", func(v *Values) *uint32 { return &v.PlaylistMembers }, 0, 1000},
	{"apps_per_user", func(v *Values) *uint32 { return &v.AppsPerUser }, 0, 1000},
	{"corrections_per_user", func(v *Values) *uint32 { return &v.CorrectionsPerUser }, 0, 100_000},
	{"covers_per_hour", func(v *Values) *uint32 { return &v.CoversPerHour }, 1, 100_000},
	{"covers_bytes", func(v *Values) *uint32 { return &v.CoversBytes }, 0, 2_000_000_000},
	{"imports_waiting", func(v *Values) *uint32 { return &v.ImportsWaiting }, 1, 100},
	{"streams_per_address", func(v *Values) *uint32 { return &v.StreamsPerAddress }, 1, 1000},
	// The public service asks for no more than one call a second.
	{"musicbrainz_interval_ms", func(v *Values) *uint32 { return &v.MusicbrainzIntervalMS }, 1000, 60_000},
	// 50 plays of 30 seconds, the most one answer of a service has, take 25 minutes.
	{"connection_busy_seconds", func(v *Values) *uint32 { return &v.ConnectionBusySeconds }, 60, 1500},
	{"connection_quiet_seconds", func(v *Values) *uint32 { return &v.ConnectionQuietSeconds }, 60, 1500},
}

// words is what the website shows. Only it reads these, so no process keeps them.
type words struct {
	key, fallback   string
	most            int
	required, lines bool
}

var allWords = []words{
	{key: "site_name", fallback: "fmtracker", most: 40, required: true},
	{key: "site_address", fallback: "fmtracker.net", most: 60, required: true},
	{key: "site_description", most: 200},
	{key: "home_title", most: 80},
	{key: "home_text", most: 500, lines: true},
	{key: "footer_text", most: 200},
	{key: "accent", fallback: "#58bfff", most: 7, required: true},
	{key: "banner_text", most: 300},
	{key: "banner_link", most: 300},
	{key: "banner_tone", fallback: "info", most: 7, required: true},
}

var tones = []string{"info", "warning"}

func (w words) clean(raw string) (string, bool) {
	if raw == "" {
		return "", !w.required
	}
	switch {
	case w.key == "accent":
		return text.CleanColor(raw)
	case w.key == "banner_tone":
		return raw, slices.Contains(tones, raw)
	case w.key == "banner_link":
		return raw, isLink(raw) && len(raw) <= w.most
	case w.lines:
		return text.CleanBlock(raw, w.most)
	}
	return text.CleanLine(raw, w.most)
}

// isLink accepts a path of the website or a web address, so that no link can run a script.
func isLink(s string) bool {
	for i := range len(s) {
		if s[i] <= ' ' || s[i] == '\\' || s[i] >= 0x7f {
			return false
		}
	}
	if strings.HasPrefix(s, "/") {
		return !strings.HasPrefix(s, "//")
	}
	return strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "http://")
}

// Cache is this process's copy of the values.
type Cache struct {
	config config.Config
	q      *db.Queries

	mu     sync.Mutex
	values Values
	readAt time.Time

	reading sync.Mutex // held while reading, so that an older answer cannot replace a newer one
}

const maxAge = 5 * time.Second

// NewCache starts with the defaults.
func NewCache(c config.Config, q *db.Queries) *Cache {
	return &Cache{config: c, q: q, values: Defaults(c)}
}

// Current returns the values that hold now.
func (c *Cache) Current() Values {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.values
}

// Refresh reads the settings again when they are old. Others go on with the last ones meanwhile, and
// so does everyone while the database cannot be read. The caller holds no connection.
func (c *Cache) Refresh(ctx context.Context) {
	c.mu.Lock()
	if !c.readAt.IsZero() && time.Since(c.readAt) < maxAge {
		c.mu.Unlock()
		return
	}
	c.readAt = time.Now()
	c.mu.Unlock()
	if err := c.Read(ctx); err != nil {
		logx.Warn("settings", "settings stay as they were: %v", err)
	}
}

// Read reads the settings now.
func (c *Cache) Read(ctx context.Context) error {
	c.reading.Lock()
	defer c.reading.Unlock()
	rows, err := c.q.SettingsStored(ctx)
	if err != nil {
		return err
	}
	values := apply(Defaults(c.config), rows)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.values = values
	return nil
}

// apply skips numbers that cannot be read, which leaves the default.
func apply(values Values, rows []db.Setting) Values {
	for _, row := range rows {
		for _, t := range toggles {
			if t.key == row.Key {
				*t.field(&values) = row.Value == "true"
			}
		}
		for _, l := range limits {
			if n, ok := compat.ParseUint(row.Value, 32); ok && l.key == row.Key {
				*l.field(&values) = uint32(n)
			}
		}
	}
	return values
}

// Texts returns what the website shows, by key.
func Texts(ctx context.Context, q *db.Queries) (map[string]string, error) {
	rows, err := q.SettingsStored(ctx)
	if err != nil {
		return nil, err
	}
	return shown(rows), nil
}

func shown(rows []db.Setting) map[string]string {
	out := map[string]string{}
	for _, w := range allWords {
		out[w.key] = w.fallback
	}
	for _, row := range rows {
		if _, ok := out[row.Key]; ok {
			out[row.Key] = row.Value
		}
	}
	return out
}

// Item is one setting as an owner sees it.
type Item struct {
	Key     string   `json:"key"`
	Type    string   `json:"type"`
	Value   any      `json:"value"`
	Default any      `json:"default"`
	Min     *uint32  `json:"min,omitzero"`
	Max     *uint32  `json:"max,omitzero"`
	Choices []string `json:"choices,omitzero"`
}

// List returns every setting.
func List(ctx context.Context, q *db.Queries, c config.Config) ([]Item, error) {
	rows, err := q.SettingsStored(ctx)
	if err != nil {
		return nil, err
	}
	var items []Item
	texts := shown(rows)
	for _, w := range allWords {
		item := Item{Key: w.key, Type: "text", Value: texts[w.key], Default: w.fallback, Min: new(uint32(0)), Max: new(uint32(w.most))}
		if w.required {
			item.Min = new(uint32(1))
		}
		switch w.key {
		case "accent":
			item.Type = "color"
		case "banner_tone":
			item.Type, item.Choices = "choice", tones
		}
		items = append(items, item)
	}
	defaults := Defaults(c)
	values := apply(defaults, rows)
	for _, t := range toggles {
		items = append(items, Item{Key: t.key, Type: "switch", Value: *t.field(&values), Default: *t.field(&defaults)})
	}
	for _, l := range limits {
		items = append(items, Item{Key: l.key, Type: "number", Value: *l.field(&values), Default: *l.field(&defaults), Min: new(l.least), Max: new(l.most)})
	}
	return items, nil
}

// Encode returns what the database keeps for a JSON value, unless key cannot have it.
func Encode(key string, value jsontext.Value) (string, bool) {
	kind := value.Kind()
	for _, w := range allWords {
		if w.key == key {
			raw, err := jsontext.AppendUnquote(nil, value)
			if kind != '"' || err != nil {
				return "", false
			}
			return w.clean(string(raw))
		}
	}
	for _, t := range toggles {
		if t.key == key {
			return string(value), kind == 't' || kind == 'f'
		}
	}
	for _, l := range limits {
		if l.key == key {
			n, ok := compat.ParseInt(string(value), 64) // refuses "5" and 5.0
			ok = ok && string(value) != "-0" && n >= int64(l.least) && n <= int64(l.most)
			return strconv.FormatInt(n, 10), ok
		}
	}
	return "", false
}

// IsKey reports whether there is such a setting.
func IsKey(key string) bool {
	return slices.ContainsFunc(allWords, func(w words) bool { return w.key == key }) ||
		slices.ContainsFunc(toggles, func(t toggle) bool { return t.key == key }) ||
		slices.ContainsFunc(limits, func(l limit) bool { return l.key == key })
}
