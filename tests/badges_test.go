package tests

import (
	"net/http"
	"strings"
	"testing"
)

func TestAProfileShowsUpToThreeBadgesAndKeepsTheOthersToItself(t *testing.T) {
	s := start(t, nil)
	ada, bob := s.user("ada"), s.user("bob")
	kinds := func(token string) string {
		t.Helper()
		answer := parse[struct {
			Items []struct {
				Kind   string `json:"kind"`
				Value  int64  `json:"value"`
				Artist *struct {
					ID   int64  `json:"id"`
					Name string `json:"name"`
				} `json:"artist"`
				Shown bool `json:"shown"`
			} `json:"items"`
		}](t, s.want(200, s.json(http.MethodGet, "/v1/users/ada/badges", token, nil)))
		var list []string
		for _, item := range answer.Items {
			kind := item.Kind
			if item.Artist != nil {
				kind += "=" + item.Artist.Name
			}
			if !item.Shown {
				kind = "(" + kind + ")"
			}
			list = append(list, kind)
		}
		return strings.Join(list, " ")
	}
	show := func(token string, shown any) response {
		return s.json(http.MethodPut, "/v1/me/badges", token, object{"shown": shown})
	}
	equal(t, "", kinds(""))
	playOnce(s, ada, "Burial", "Archangel", "Untrue", 1_577_836_740)
	s.Exec(`insert into badges (user_id, kind, value, artist_id) select u.id, k.kind, 1000, case when k.kind = 'devoted' then a.id end
		from users u, artists a, unnest(array['countries', 'plays', 'devoted', 'streak']) k (kind) where u.username = 'ada'`)
	equal(t, "streak devoted=Burial plays", kinds(""))
	equal(t, "streak devoted=Burial plays (countries)", kinds(ada.token))

	s.want(204, show(ada.token, []string{"countries", "early", "streak"}))
	equal(t, "countries streak", kinds(bob.token))
	equal(t, "countries streak (devoted=Burial) (plays)", kinds(ada.token))
	for _, bad := range []any{nil, []string{"nice"}, []string{"plays", "plays"}, []string{"early", "streak", "plays", "artists"}} {
		s.want(400, show(ada.token, bad))
	}
	s.want(401, show("", []string{}))
	s.want(204, show(ada.token, []string{}))
	equal(t, "", kinds(bob.token))
	equal(t, "(streak) (devoted=Burial) (plays) (countries)", kinds(ada.token))

	s.want(200, s.json(http.MethodPatch, "/v1/me", ada.token, object{"is_private": true}))
	s.want(404, s.json(http.MethodGet, "/v1/users/ada/badges", bob.token, nil))
}
