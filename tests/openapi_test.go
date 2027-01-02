package tests

import (
	"compress/gzip"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/config"
)

func TestTheServedOpenAPIDocumentCoversEveryRoute(t *testing.T) {
	// One address asks for all of it.
	s := start(t, func(c *config.Config) { c.AnonRate = 0 })
	r := s.want(200, s.request(http.MethodGet, "/openapi.yaml", ""))
	equal(t, "application/yaml", r.header("Content-Type"))
	compressed := s.want(200, s.request(http.MethodGet, "/openapi.yaml", "", "Accept-Encoding: br, gzip"))
	equal(t, "gzip", compressed.header("Content-Encoding"))
	reader, err := gzip.NewReader(strings.NewReader(compressed.body))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, r.body, string(plain))
	for _, path := range []string{
		"/healthz",
		"/openapi.yaml",
		"/v1/auth/register",
		"/v1/auth/login",
		"/v1/auth/logout",
		"/v1/me",
		"/v1/me/password",
		"/v1/me/tokens",
		"/v1/me/tokens/{id}",
		"/v1/me/lastfm/approve",
		"/v1/me/neighbours",
		"/v1/me/recommendations",
		"/v1/scrobbles",
		"/v1/scrobbles/{id}",
		"/v1/now-playing",
		"/v1/users/{username}",
		"/v1/users/{username}/scrobbles",
		"/v1/users/{username}/stats/summary",
		"/v1/users/{username}/stats/activity",
		"/v1/users/{username}/top/{kind}",
		"/v1/users/{username}/similarity",
		"/v1/users/{username}/shared",
		"/v1/artists/{id}",
		"/v1/albums/{id}",
		"/v1/tracks/{id}",
		"/v1/genres",
		"/v1/genres/{id}",
		"/v1/art/albums/{id}",
		"/v1/art/artists/{id}",
		"/v1/art/tracks/{id}",
		"/1/submit-listens",
		"/1/validate-token",
		"/1/playing-now/delete",
		"/2.0/",
		"/api/auth/",
		"/v1/me/apps",
		"/v1/me/apps/{id}",
		"/v1/apps/{client_id}",
		"/oauth/authorize",
		"/v1/me/oauth/authorize",
		"/oauth/device_authorization",
		"/v1/me/oauth/device/{user_code}",
		"/v1/me/oauth/device",
		"/oauth/token",
		"/oauth/revoke",
		"/v1/me/authorizations",
		"/v1/me/authorizations/{client_id}",
		"/v1/me/lastfm/authorize",
		"/v1/me/loves/{kind}/{id}",
		"/v1/users/{username}/loves",
		"/v1/me/pins",
		"/v1/me/badges",
		"/v1/me/theme",
		"/v1/users/{username}/badges",
		"/v1/users/{username}/pins",
		"/v1/admin/users/{username}/pins",
		"/v1/art/covers/{key}",
		"/v1/me/covers/{track}",
		"/v1/search",
		"/v1/me/corrections",
		"/v1/me/corrections/{id}",
		"/v1/me/export",
		"/v1/me/imports",
		"/v1/me/imports/{id}",
		"/v1/artists",
		"/v1/albums",
		"/v1/tracks",
		"/v1/users/{username}/now-playing",
		"/v1/users",
		"/v1/charts/{kind}",
		"/v1/artists/{id}/top/{kind}",
		"/v1/albums/{id}/tracks",
		"/v1/artists/{id}/listeners",
		"/v1/albums/{id}/listeners",
		"/v1/tracks/{id}/listeners",
		"/v1/artists/{id}/activity",
		"/v1/albums/{id}/activity",
		"/v1/tracks/{id}/activity",
		"/v1/me/following/{username}",
		"/v1/me/following/activity",
		"/v1/users/{username}/followers",
		"/v1/users/{username}/following",
		"/v1/users/{username}/playlists",
		"/v1/me/playlists",
		"/v1/playlists/{id}",
		"/v1/playlists/{id}/tracks/{track}",
		"/v1/playlists/{id}/invite",
		"/v1/playlists/{id}/members",
		"/v1/playlists/{id}/members/{username}",
		"/v1/me/connections",
		"/v1/me/connections/{service}",
		"/v1/me/connections/{service}/authorize",
		"/v1/admin/overview",
		"/v1/admin/admins",
		"/v1/admin/admins/{username}",
		"/v1/admin/settings",
		"/v1/admin/log",
		"/v1/admin/users",
		"/v1/admin/users/{username}",
		"/v1/admin/users/{username}/avatar",
		"/v1/admin/users/{username}/banner",
		"/v1/admin/users/{username}/background",
		"/v1/me/background",
		"/v1/admin/users/{username}/suspension",
		"/v1/admin/users/{username}/sign-out",
		"/v1/admin/users/{username}/reset",
		"/v1/admin/shouts",
		"/v1/admin/shouts/{id}",
		"/v1/admin/playlists",
		"/v1/admin/playlists/{id}",
		"/v1/admin/apps",
		"/v1/admin/apps/{id}",
		"/v1/admin/{kind}/{id}",
		"/v1/admin/{kind}/{id}/merge",
		"/v1/admin/{kind}/{id}/lookup",
		"/v1/admin/{kind}/{id}/picture",
		"/v1/admin/{kind}/{id}/picture/sources",
		"/v1/admin/artists/{id}/split",
		"/v1/admin/art/refetch",
		"/v1/site",
		"/v1/auth/reset",
	} {
		if !strings.Contains(r.body, "\n  "+path+":\n") && !strings.Contains(r.body, "\n  \""+path+"\":\n") {
			t.Errorf("undocumented: %s", path)
		}
	}

	// And every operation it describes is served.
	path, operations := "", 0
	parameter := regexp.MustCompile(`\{\w+\}`)
	line := regexp.MustCompile(`(?m)^  "?(/[^":]*)"?:$|^    (get|post|put|patch|delete):$`)
	for _, found := range line.FindAllStringSubmatch(r.body, -1) {
		if found[1] != "" {
			path = parameter.ReplaceAllString(strings.ReplaceAll(found[1], "{kind}", "artists"), "1")
			continue
		}
		operations++
		if answer := s.request(strings.ToUpper(found[2]), path, ""); strings.Contains(answer.body, "no such route") {
			t.Errorf("documented but not served: %s %s", found[2], path)
		}
	}
	equal(t, true, operations > 100)
}
