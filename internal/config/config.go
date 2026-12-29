// Package config reads the FEMME_ environment variables.
package config

import (
	"encoding/hex"
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"github.com/fmtracker/femme/internal/compat"
)

// Config is the environment of the process.
type Config struct {
	DatabaseURL string
	Listen      netip.AddrPort
	DBPool      uint16
	CORSOrigin  string // empty when unset, as are the other addresses without a default
	TrustProxy  bool
	WebURL      string
	// PublicURL is where clients reach this server; Last.fm responses carry absolute links and images.
	PublicURL       string
	MBMirrorURL     string
	MBPublicURL     string
	MBMinIntervalMS uint32
	CAAURL          string
	DeezerURL       string
	ITunesURL       string
	TidalAuthURL    string
	TidalAPIURL     string
	// TidalClientID and TidalClientSecret are of an app; without them, Tidal is not asked for covers.
	TidalClientID     string
	TidalClientSecret string
	// AnonRate and KeyRate are the reads per minute from one address without a token, and with an
	// API key; 0 is no limit.
	AnonRate uint32
	KeyRate  uint32
	// S3 is where images users sent are kept; without one they stay in the database.
	S3 *Bucket
	// ConnectionsKey encrypts the tokens of connected accounts; without one nobody can connect any.
	ConnectionsKey *[32]byte
	SpotifyAuthURL string
	SpotifyAPIURL  string
	// SpotifyClientID and SpotifyClientSecret are of the app that searches for covers. Connected
	// accounts have apps of their own.
	SpotifyClientID     string
	SpotifyClientSecret string
	// SpotifyState is a file that keeps what those searches found, and how many there were.
	SpotifyState string
}

// Bucket is an S3-compatible bucket, named in the path, which every such service accepts.
type Bucket struct {
	Endpoint  string // such as https://s3.eu-central-1.amazonaws.com, without a slash at the end
	Name      string
	Region    string
	AccessKey string
	SecretKey string
}

var (
	// ErrMissingDatabaseURL is an unset FEMME_DATABASE_URL.
	ErrMissingDatabaseURL = errors.New("MissingFemmeDatabaseUrl")
	// ErrInvalidValue is a variable that cannot be read.
	ErrInvalidValue = errors.New("InvalidValue")
)

// Default holds what the variables fall back to.
func Default() Config {
	return Config{
		Listen:          netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), 5882),
		DBPool:          16,
		MBPublicURL:     "https://musicbrainz.org",
		MBMinIntervalMS: 1100,
		CAAURL:          "https://coverartarchive.org",
		DeezerURL:       "https://api.deezer.com",
		ITunesURL:       "https://itunes.apple.com",
		TidalAuthURL:    "https://auth.tidal.com",
		TidalAPIURL:     "https://openapi.tidal.com/v2",
		AnonRate:        120,
		KeyRate:         600,
		SpotifyAuthURL:  "https://accounts.spotify.com",
		SpotifyAPIURL:   "https://api.spotify.com",
	}
}

// FromEnv reads the variables. An empty one counts as unset.
func FromEnv(getenv func(string) string) (Config, error) {
	c := Default()
	// Not DATABASE_URL: a shell often has that set for another project, and migrate would change its database.
	if c.DatabaseURL = getenv("FEMME_DATABASE_URL"); c.DatabaseURL == "" {
		return Config{}, ErrMissingDatabaseURL
	}
	ok := true
	if v := getenv("FEMME_LISTEN"); v != "" {
		c.Listen, ok = parseListen(v)
	}
	if v := getenv("FEMME_DB_POOL"); v != "" {
		n, valid := compat.ParseUint(v, 16)
		c.DBPool = uint16(n)
		ok = ok && valid && n > 0
	}
	if v := getenv("FEMME_TRUST_PROXY"); v != "" {
		c.TrustProxy = v == "1"
		ok = ok && (v == "0" || v == "1")
	}
	for name, field := range map[string]*uint32{"FEMME_MB_MIN_INTERVAL_MS": &c.MBMinIntervalMS, "FEMME_ANON_RATE": &c.AnonRate, "FEMME_KEY_RATE": &c.KeyRate} {
		if v := getenv(name); v != "" {
			n, valid := compat.ParseUint(v, 32)
			*field = uint32(n)
			ok = ok && valid
		}
	}
	for name, field := range map[string]*string{
		"FEMME_CORS_ORIGIN": &c.CORSOrigin, "FEMME_WEB_URL": &c.WebURL, "FEMME_PUBLIC_URL": &c.PublicURL,
		"FEMME_MB_MIRROR_URL": &c.MBMirrorURL, "FEMME_MB_PUBLIC_URL": &c.MBPublicURL, "FEMME_CAA_URL": &c.CAAURL,
		"FEMME_DEEZER_URL": &c.DeezerURL, "FEMME_ITUNES_URL": &c.ITunesURL,
		"FEMME_TIDAL_AUTH_URL": &c.TidalAuthURL, "FEMME_TIDAL_API_URL": &c.TidalAPIURL,
		"FEMME_TIDAL_CLIENT_ID": &c.TidalClientID, "FEMME_TIDAL_CLIENT_SECRET": &c.TidalClientSecret,
		"FEMME_SPOTIFY_AUTH_URL": &c.SpotifyAuthURL, "FEMME_SPOTIFY_API_URL": &c.SpotifyAPIURL,
		"FEMME_SPOTIFY_CLIENT_ID": &c.SpotifyClientID, "FEMME_SPOTIFY_CLIENT_SECRET": &c.SpotifyClientSecret, "FEMME_SPOTIFY_STATE": &c.SpotifyState,
	} {
		if v := getenv(name); v != "" {
			*field = v
		}
	}
	bucket, valid := bucketFrom(getenv)
	c.S3 = bucket
	ok = ok && valid
	if v := getenv("FEMME_CONNECTIONS_KEY"); v != "" {
		key, err := hex.DecodeString(v)
		if err != nil || len(key) != 32 {
			return Config{}, ErrInvalidValue
		}
		c.ConnectionsKey = (*[32]byte)(key)
	}
	if !ok {
		return Config{}, ErrInvalidValue
	}
	return c, nil
}

// bucketFrom wants all of it or nothing: with a part missing, images would quietly go to the database.
func bucketFrom(getenv func(string) string) (*Bucket, bool) {
	b := Bucket{
		Endpoint:  getenv("FEMME_S3_ENDPOINT"),
		Name:      getenv("FEMME_S3_BUCKET"),
		Region:    getenv("FEMME_S3_REGION"),
		AccessKey: getenv("FEMME_S3_ACCESS_KEY_ID"),
		SecretKey: getenv("FEMME_S3_SECRET_ACCESS_KEY"),
	}
	if b.Endpoint == "" && b.Name == "" && b.AccessKey == "" && b.SecretKey == "" {
		return nil, true
	}
	if b.Endpoint == "" || b.Name == "" || b.AccessKey == "" || b.SecretKey == "" {
		return nil, false
	}
	if b.Region == "" {
		b.Region = "us-east-1"
	}
	b.Endpoint = strings.TrimRight(b.Endpoint, "/")
	u, err := url.Parse(b.Endpoint)
	if err != nil || u.Host == "" || strings.Contains(b.Endpoint, "?") || u.Scheme != "https" && u.Scheme != "http" {
		return nil, false
	}
	for i := range len(b.Name) {
		if c := b.Name[i]; !compat.IsAlnum(c) && c != '.' && c != '-' {
			return nil, false
		}
	}
	return &b, true
}

// parseListen reads "1.2.3.4:80" or "[::]:80". Without a port the system picks one.
func parseListen(s string) (netip.AddrPort, bool) {
	host, port := s, "0"
	if i := strings.LastIndexByte(s, ':'); i >= 0 && !strings.HasSuffix(s, "]") {
		host, port = s[:i], s[i+1:]
	}
	bracketed := strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]")
	addr, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
	n, ok := compat.ParseUint(port, 16)
	return netip.AddrPortFrom(addr, uint16(n)), err == nil && ok && addr.Zone() == "" && addr.Is6() == bracketed
}
