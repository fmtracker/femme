package tests

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/redirects"
)

// What joining moves is tested in internal/redirects. This is what the API answers afterwards.
func TestTwoNamesOfAnArtistBecomeOneForEveryoneWithEverythingTheyHad(t *testing.T) {
	s := start(t, nil)
	const kesha = "fab34286-0000-4000-8000-000000000001"
	ann, bob := s.user("ann"), s.user("bob")
	s.submit(ann.id,
		catalog.Submission{Artist: "Ke$ha", Title: "TiK ToK", Album: new("Animal"), ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "Kesha", Title: "Tik Tok", Album: new("Animal"), ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "Kesha", Title: "Praying", ListenedAt: 1_700_001_000})
	s.submit(bob.id,
		catalog.Submission{Artist: "Ke$ha", Title: "TiK ToK", Album: new("Animal"), ListenedAt: 1_700_000_000},
		catalog.Submission{Artist: "Ke$ha", Title: "Blow", ListenedAt: 1_700_002_000},
		catalog.Submission{Artist: "Sasha", Title: "Xpander", ListenedAt: 1_700_003_000})
	old := s.Count("select id from artists where name = 'Ke$ha'")
	s.Exec("insert into loves (user_id, kind, item_id) select $1::bigint, 'artists', id from artists where name in ('Ke$ha', 'Kesha')", ann.id)
	s.Exec("update artists set mbid = $1 where name in ('Ke$ha', 'Kesha')", kesha)
	conn, err := s.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = redirects.Join(t.Context(), conn, kesha, "Kesha", []string{"KESHA", "Ke$ha", "Kesha Rose Sebert"})
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}

	// New plays and lookups by either name, and the old address.
	s.submit(bob.id, catalog.Submission{Artist: "ke$HA", Title: "Die Young", ListenedAt: 1_700_004_000})
	for _, path := range []string{fmt.Sprintf("/v1/artists/%d", old), "/v1/artists?name=Ke%24ha", "/v1/artists?name=kesha", "/v1/artists?mbid=" + kesha} {
		artist := read[struct {
			ID    int64  `json:"id"`
			Name  string `json:"name"`
			Plays int64  `json:"plays"`
		}](s, path, "")
		equal(t, "Kesha", artist.Name)
		equal(t, 5, artist.Plays)
	}
	found := s.want(200, s.request(http.MethodGet, "/v1/search?q=ke%24ha&kind=artists", ""))
	contains(t, found.body, `"Kesha"`)
	equal(t, false, strings.Contains(found.body, "Ke$ha"))

	// Loving the artist by its old id loves the one that is left.
	if love := s.json(http.MethodPut, fmt.Sprintf("/v1/me/loves/artists/%d", old), bob.token, nil); love.status >= 300 {
		t.Fatalf("love refused: %d %s", love.status, love.body)
	}
	s.Expect(2, "select count(*) from loves l join artists a on a.id = l.item_id where l.kind = 'artists' and a.name = 'Kesha'")
}
