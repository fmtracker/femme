package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fmtracker/femme/internal/apptest"
	"github.com/fmtracker/femme/internal/config"
)

func TestFullHouseAnswersAtOnce(t *testing.T) {
	liebe := apptest.StartUpstream(t, apptest.Route{Match: "/art/", Body: "\x89PNG\r\n\x1a\n-pixels", ContentType: "image/png"})
	a := apptest.Start(t, func(c *config.Config) { c.LiebeURL = liebe.URL })
	a.Exec("insert into artists (id, name, name_key) overriding system value values (1, 'A', 'a')")
	s := &Server{App: a.App}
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
	if liebe.Count("/") != 0 {
		t.Error("liebe was asked")
	}
	// Each gives its place back.
	s.fetches.Give("a")
	for range 3 {
		ask("liebe", "public, max-age=86400")
	}
}
