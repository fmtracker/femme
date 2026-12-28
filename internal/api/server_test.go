package api

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// The paths and what they match are those of the router femme had before Gin.
func TestSlashesAndEscapesInPaths(t *testing.T) {
	router := gin.New()
	router.RedirectTrailingSlash = false
	got := ""
	router.GET("/healthz", func(*gin.Context) { got = "healthz" })
	router.GET("/v1/users", func(*gin.Context) { got = "users" })
	router.GET("/v1/users/:username", func(c *gin.Context) { got = "user " + strings.TrimSuffix(c.Param("username"), noSegment) })
	router.GET("/v1/users/:username/playlists", func(c *gin.Context) { got = "playlists " + c.Param("username") })
	for path, want := range map[string]string{
		"/healthz": "healthz", "/healthz/": "healthz", "/healthz//": "healthz", "/healthz///": "", "//healthz": "", "/": "", "//": "",
		"/v1/users": "users", "/v1/users/": "users", "/v1/users//": "users", "/v1/users///": "user ", "/v1/users//playlists": "playlists ",
		"/v1//users": "", "/v1/users/%61da": "user %61da", "/v1/users/a+b": "user a+b", "/v1/users/a%2Fb": "user a%2Fb", "/v1/user%73": "", "/Healthz": "",
	} {
		got = ""
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.URL.Path, r.URL.RawPath = routePath(rawPath(r)), ""
		router.ServeHTTP(httptest.NewRecorder(), r)
		if got != want {
			t.Errorf("%s matched %q, want %q", path, got, want)
		}
	}
}

func TestAnIPv4AddressIsNotListenedOnOverIPv6(t *testing.T) {
	listener, err := openListener(t.Context(), netip.MustParseAddrPort("0.0.0.0:0"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	if got := netip.MustParseAddrPort(listener.Addr().String()); !got.Addr().Is4() {
		t.Errorf("listens on %s", got)
	}
}
