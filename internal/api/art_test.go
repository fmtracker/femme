package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/art"
	"github.com/fmtracker/femme/internal/config"
)

func TestFullHouseAnswersAtOnce(t *testing.T) {
	deezer := apptest.StartUpstream(t,
		apptest.Route{Match: "/search/artist", Body: `{"data":[{"name":"A","picture_medium":"{url}/picture"}]}`},
		apptest.Route{Match: "/picture", Body: "\x89PNG\r\n\x1a\n-pixels", ContentType: "image/png"},
	)
	a := apptest.Start(t, func(c *config.Config) { c.DeezerURL = deezer.URL })
	a.Exec("insert into artists (id, name, name_key) overriding system value values (1, 'A', 'a')")
	s := &Server{App: a.App, finder: art.NewFinder(a.App)}
	handler := s.routes()
	ask := func(source, cacheControl string) {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/art/artists/1", nil))
		if w.Code != http.StatusOK || w.Header().Get("X-Art-Source") != source || w.Header().Get("Cache-Control") != cacheControl {
			t.Errorf("got %d from %q with %q", w.Code, w.Header().Get("X-Art-Source"), w.Header().Get("Cache-Control"))
		}
	}
	for i := range 16 {
		s.fetches.Take(string(rune('a' + i)))
	}
	// A browser that kept it would go on showing it instead of the real image.
	ask("placeholder", "no-store")
	if deezer.Count("/") != 0 {
		t.Error("deezer was asked")
	}
	// Each gives its place back.
	s.fetches.Give("a")
	for range 3 {
		ask("deezer", "public, max-age=86400")
	}
	if deezer.Count("/") != 2 {
		t.Errorf("asked for %v, want one search and one image", deezer.Requests())
	}
}
