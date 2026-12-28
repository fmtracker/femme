package tests

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/fmtracker/femme/internal/auth"
)

func TestOnlyAdminsSeeTheOverviewAndOwnersAddAndRemoveEachOtherButNotTheLastOne(t *testing.T) {
	s := start(t, nil)
	ada, grace := s.user("ada"), s.user("Grace")
	s.Exec("update users set is_private = true where id = $1", grace.id)
	player := s.newToken(ada.id, auth.TokenAPI)

	for _, path := range []string{"/v1/admin/overview", "/v1/admin/admins"} {
		s.want(401, s.json(http.MethodGet, path, "", nil))
		s.want(403, s.json(http.MethodGet, path, ada.token, nil))
	}
	s.want(403, s.json(http.MethodPut, "/v1/admin/admins/ada", ada.token, nil))
	s.want(400, s.json(http.MethodPatch, "/v1/me", ada.token, object{"role": "owner"}))
	s.Expect(0, "select count(*) from users where role is not null")

	s.Exec("update users set role = 'owner' where id = $1", ada.id)
	equal(t, true, parse[struct {
		IsAdmin bool `json:"is_admin"`
	}](t, s.json(http.MethodGet, "/v1/me", ada.token, nil)).IsAdmin)
	s.want(403, s.json(http.MethodGet, "/v1/admin/overview", player, nil))

	s.want(409, s.json(http.MethodDelete, "/v1/admin/admins/ada", ada.token, nil))
	for _, name := range []string{"nobody", "no%20one"} {
		s.want(404, s.json(http.MethodPut, "/v1/admin/admins/"+name, ada.token, object{"role": "owner"}))
		s.want(404, s.json(http.MethodDelete, "/v1/admin/admins/"+name, ada.token, nil))
	}
	// In any case, private or not, and again.
	s.want(400, s.json(http.MethodPut, "/v1/admin/admins/GRACE", ada.token, object{"role": "king"}))
	// One who only moderates does not count as an owner.
	s.want(204, s.json(http.MethodPut, "/v1/admin/admins/GRACE", ada.token, object{"role": "moderator"}))
	s.want(409, s.json(http.MethodPut, "/v1/admin/admins/ada", ada.token, object{"role": "moderator"}))
	for range 2 {
		s.want(204, s.json(http.MethodPut, "/v1/admin/admins/GRACE", ada.token, object{"role": "owner"}))
	}
	admins := parse[struct {
		Items []struct {
			Username string `json:"username"`
		} `json:"items"`
	}](t, s.json(http.MethodGet, "/v1/admin/admins", grace.token, nil)).Items
	equal(t, 2, len(admins))
	equal(t, "Grace", admins[1].Username)

	s.want(204, s.json(http.MethodDelete, "/v1/admin/admins/ada", grace.token, nil))
	s.want(204, s.json(http.MethodDelete, "/v1/admin/admins/ada", grace.token, nil))
	s.want(403, s.json(http.MethodGet, "/v1/admin/overview", ada.token, nil))
	s.want(409, s.json(http.MethodDelete, "/v1/admin/admins/grace", grace.token, nil))
}

func TestTwoAdminsWhoRemoveEachOtherAtOnceLeaveOne(t *testing.T) {
	s := start(t, nil)
	ada, grace := s.user("ada"), s.user("grace")
	for range 10 {
		s.Exec("update users set role = 'owner'")
		statuses := make([]int, 2)
		var both sync.WaitGroup
		both.Go(func() { statuses[0] = s.json(http.MethodDelete, "/v1/admin/admins/grace", ada.token, nil).status })
		both.Go(func() { statuses[1] = s.json(http.MethodDelete, "/v1/admin/admins/ada", grace.token, nil).status })
		both.Wait()
		slices.Sort(statuses)
		if !slices.Equal(statuses, []int{204, 403}) {
			t.Fatalf("statuses %v", statuses)
		}
		s.Expect(1, "select count(*) from users where role is not null")
	}
}

func TestTheOverviewCountsPeoplePlaysAndWaitingWork(t *testing.T) {
	s := start(t, nil)
	ada := s.user("ada")
	s.user("grace")
	s.Exec("update users set role = 'owner' where id = $1", ada.id)
	s.Exec("update users set created_at = now() - interval '8 days' where id = $1", ada.id)
	now := s.Count("select extract(epoch from now())::bigint")
	const day = 24 * 60 * 60
	s.want(200, s.json(http.MethodPost, "/v1/scrobbles", ada.token, object{"scrobbles": []object{
		{"artist": "A", "title": "Today", "listened_at": now - 600},
		{"artist": "A", "title": "This week", "listened_at": now - 3*day},
		{"artist": "A", "title": "Long ago", "listened_at": now - 30*day},
	}}))
	s.want(204, s.json(http.MethodPut, "/v1/now-playing", ada.token, object{"artist": "A", "title": "Today"}))

	type overview struct {
		Users          int64 `json:"users"`
		NewUsers       int64 `json:"new_users"`
		ActiveUsers    int64 `json:"active_users"`
		ListeningNow   int64 `json:"listening_now"`
		PlaysDay       int64 `json:"plays_day"`
		PlaysWeek      int64 `json:"plays_week"`
		LookupsWaiting int64 `json:"lookups_waiting"`
		ImportsWaiting int64 `json:"imports_waiting"`
	}
	equal(t,
		overview{Users: 2, NewUsers: 1, ActiveUsers: 1, ListeningNow: 1, PlaysDay: 1, PlaysWeek: 2, LookupsWaiting: 3, ImportsWaiting: 0},
		parse[overview](t, s.json(http.MethodGet, "/v1/admin/overview", ada.token, nil)))
}
