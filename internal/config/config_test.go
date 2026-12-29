package config

import (
	"errors"
	"maps"
	"testing"
)

func load(vars map[string]string) (Config, error) {
	return FromEnv(func(name string) string { return vars[name] })
}

func TestOnlyTheDatabaseIsRequired(t *testing.T) {
	if _, err := load(map[string]string{"DATABASE_URL": "postgresql://other"}); !errors.Is(err, ErrMissingDatabaseURL) {
		t.Fatalf("got %v", err)
	}
	c, err := load(map[string]string{"FEMME_DATABASE_URL": "postgresql://x", "FEMME_WEB_URL": ""})
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen.String() != "127.0.0.1:5882" || c.DBPool != 16 || c.CORSOrigin != "" || c.TrustProxy || c.MBMinIntervalMS != 1100 ||
		c.MBPublicURL != "https://musicbrainz.org" || c.DeezerURL != "https://api.deezer.com" || c.ITunesURL != "https://itunes.apple.com" ||
		c.TidalAPIURL != "https://openapi.tidal.com/v2" || c.CAAURL != "https://coverartarchive.org" || c.S3 != nil {
		t.Errorf("defaults: %+v", c)
	}
}

func TestBucketNeedsAllButTheRegion(t *testing.T) {
	vars := map[string]string{"FEMME_DATABASE_URL": "postgresql://x"}
	for _, pair := range [][2]string{{"FEMME_S3_ENDPOINT", "https://s3.example/"}, {"FEMME_S3_BUCKET", "femme"}, {"FEMME_S3_ACCESS_KEY_ID", "id"}} {
		vars[pair[0]] = pair[1]
		if _, err := load(vars); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("after %s: %v", pair[0], err)
		}
	}
	vars["FEMME_S3_SECRET_ACCESS_KEY"] = "secret"
	c, err := load(vars)
	if err != nil || c.S3.Endpoint != "https://s3.example" || c.S3.Region != "us-east-1" {
		t.Errorf("got %+v, %v", c.S3, err)
	}
	vars["FEMME_S3_ENDPOINT"] = "s3.example"
	if _, err := load(vars); !errors.Is(err, ErrInvalidValue) {
		t.Errorf("an endpoint without a scheme: %v", err)
	}
}

func TestValues(t *testing.T) {
	base := map[string]string{"FEMME_DATABASE_URL": "postgresql://x", "FEMME_LISTEN": "0.0.0.0:80", "FEMME_TRUST_PROXY": "1"}
	c, err := load(base)
	if err != nil || c.Listen.String() != "0.0.0.0:80" || !c.TrustProxy {
		t.Fatalf("got %+v, %v", c, err)
	}
	for name, value := range map[string]string{
		"FEMME_LISTEN": "localhost", "FEMME_DB_POOL": "0", "FEMME_TRUST_PROXY": "yes", "FEMME_MB_MIN_INTERVAL_MS": "-1", "FEMME_CONNECTIONS_KEY": "ab",
	} {
		vars := maps.Clone(base)
		vars[name] = value
		if _, err := load(vars); !errors.Is(err, ErrInvalidValue) {
			t.Errorf("%s=%s: %v", name, value, err)
		}
	}
	for in, want := range map[string]string{"[::]:80": "[::]:80", "1.2.3.4": "1.2.3.4:0", "[::1]": "[::1]:0"} {
		if got, ok := parseListen(in); !ok || got.String() != want {
			t.Errorf("parseListen(%q) = %v, %t", in, got, ok)
		}
	}
	for _, in := range []string{":80", "localhost:80", "::1", "1.2.3.4:", "[fe80::1%eth0]:80", "[1.2.3.4]:80"} {
		if got, ok := parseListen(in); ok {
			t.Errorf("parseListen(%q) = %v", in, got)
		}
	}
}
