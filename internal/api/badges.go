package api

import (
	"net/http"
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
)

func (s *Server) badgeRoutes(router gin.IRoutes) {
	router.GET("/v1/users/:username/badges", s.handle(listBadges))
	router.PUT("/v1/me/badges", s.handle(showBadges))
}

const maxShownBadges = 3

// badgeKind is a feat. BadgesStore tells what earns each, and BadgesOf who is a developer or was in the beta.
type badgeKind string

// Names lists the kinds, the rarest first.
func (badgeKind) Names() []string {
	return []string{"developer", "beta", "early", "streak", "devoted", "plays", "artists", "countries"}
}

// listBadges answers those shown in their order. Only the user also sees the others.
func listBadges(r *Request) error {
	user, err := loadVisibleUser(r)
	if err != nil || user == nil {
		return err
	}
	caller, err := r.Identify("Bearer")
	if err != nil {
		return err
	}
	q := r.App.Queries()
	rows, err := q.BadgesOf(r.Ctx, user.ID)
	if err != nil {
		return err
	}
	chosen, err := q.BadgesShown(r.Ctx, user.ID)
	if err != nil {
		return err
	}
	type badge struct {
		Kind   string     `json:"kind"`
		Value  int64      `json:"value"`
		Artist *namedItem `json:"artist"`
		Shown  bool       `json:"shown"`
	}
	items := []badge{}
	add := func(kind string, shown bool) {
		at := slices.IndexFunc(rows, func(row db.BadgesOfRow) bool { return row.Kind == kind })
		if at < 0 {
			return
		}
		item := badge{Kind: kind, Value: rows[at].Value, Shown: shown}
		if rows[at].ArtistID != nil && rows[at].Artist != nil {
			item.Artist = &namedItem{ID: *rows[at].ArtistID, Name: *rows[at].Artist}
		}
		items = append(items, item)
	}
	for _, kind := range chosen {
		add(kind, true)
	}
	for _, kind := range (badgeKind("")).Names() {
		if !slices.Contains(chosen, kind) {
			add(kind, chosen == nil && len(items) < maxShownBadges)
		}
	}
	if !isOwner(*user, caller) {
		items = slices.DeleteFunc(items, func(item badge) bool { return !item.Shown })
	}
	return r.JSON(http.StatusOK, itemsJSON[badge]{items})
}

func showBadges(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Shown []badgeKind `json:"shown"`
	}
	if !r.Parse(&body) || body.Shown == nil {
		return r.Fail(CodeInvalidRequest, "expected shown, a list of kinds of badges")
	}
	if len(body.Shown) > maxShownBadges {
		return r.Fail(CodeInvalidRequest, "at most %d badges show", maxShownBadges)
	}
	kinds := []string{}
	for _, kind := range body.Shown {
		if slices.Contains(kinds, string(kind)) {
			return r.Fail(CodeInvalidRequest, "each badge shows once")
		}
		kinds = append(kinds, string(kind))
	}
	if err := r.App.Queries().BadgesShow(r.Ctx, db.BadgesShowParams{UserID: caller.UserID, Kinds: kinds}); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}
