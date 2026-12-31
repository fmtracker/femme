package api

import (
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/text"
)

// Accounts, as admins see and change them. Of a private one they see how much there is, never what.
func (s *Server) adminUserRoutes(router gin.IRoutes) {
	router.GET("/v1/admin/users", s.admins(adminModerator, adminListUsers))
	router.GET("/v1/admin/users/:username", s.admins(adminModerator, adminShowUser))
	router.PATCH("/v1/admin/users/:username", s.admins(adminOwner, adminEditUser))
	router.DELETE("/v1/admin/users/:username", s.admins(adminOwner, adminDeleteUser))
	router.DELETE("/v1/admin/users/:username/avatar", s.admins(adminModerator, adminRemoveProfileImage(profiles.Avatar)))
	router.DELETE("/v1/admin/users/:username/banner", s.admins(adminModerator, adminRemoveProfileImage(profiles.Banner)))
	router.DELETE("/v1/admin/users/:username/background", s.admins(adminModerator, adminRemoveProfileImage(profiles.Behind)))
	router.DELETE("/v1/admin/users/:username/pins", s.admins(adminModerator, adminRemovePins))
	router.DELETE("/v1/admin/users/:username/eras", s.admins(adminModerator, adminRemoveEras))
	router.PUT("/v1/admin/users/:username/suspension", s.admins(adminModerator, suspendUser))
	router.DELETE("/v1/admin/users/:username/suspension", s.admins(adminModerator, unsuspendUser))
	router.POST("/v1/admin/users/:username/sign-out", s.admins(adminOwner, adminSignOut))
	router.POST("/v1/admin/users/:username/reset", s.admins(adminOwner, makeReset))
}

func adminListUsers(r *Request, _ admin) error {
	type item struct {
		ID          int64   `json:"id"`
		Username    string  `json:"username"`
		DisplayName *string `json:"display_name"`
		Avatar      *string `json:"avatar"`
		Role        *string `json:"role"`
		// IsPrivate is whether the user chose to be private, also while a suspension hides them.
		IsPrivate   bool   `json:"is_private"`
		SuspendedAt *int64 `json:"suspended_at"`
		CreatedAt   int64  `json:"created_at"`
	}
	page, err := r.adminPage()
	if page == nil {
		return err
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	filter, given := query.Get("filter")
	if !given {
		filter = "all"
	}
	if !slices.Contains([]string{"all", "suspended", "staff"}, filter) {
		return r.Fail(CodeInvalidRequest, "filter is all, suspended or staff")
	}
	rows, err := r.App.Queries().AdminUsersList(r.Ctx, db.AdminUsersListParams{Before: page.before, Q: page.q, Filter: filter, Most: page.limit + 1})
	if err != nil {
		return err
	}
	return sendPage(r, page, rows, func(row db.AdminUsersListRow) (int64, item) { return row.ID, item(row) })
}

func adminShowUser(r *Request, _ admin) error {
	type user struct {
		ID              int64   `json:"id"`
		Username        string  `json:"username"`
		DisplayName     *string `json:"display_name"`
		Avatar          *string `json:"avatar"`
		Banner          *string `json:"banner"`
		Background      *string `json:"background"`
		About           *string `json:"about"`
		Accent          *string `json:"accent"`
		Country         *string `json:"country"`
		Role            *string `json:"role"`
		IsPrivate       bool    `json:"is_private"`
		SuspendedAt     *int64  `json:"suspended_at"`
		SuspendedReason *string `json:"suspended_reason"`
		CreatedAt       int64   `json:"created_at"`
		LastPlayAt      *int64  `json:"last_play_at"`
		Plays           int64   `json:"plays"`
		Shouts          int64   `json:"shouts"`
		Playlists       int64   `json:"playlists"`
		Followers       int64   `json:"followers"`
		Following       int64   `json:"following"`
		Players         int64   `json:"players"`
		Sessions        int64   `json:"sessions"`
		Apps            int64   `json:"apps"`
		Connections     int64   `json:"connections"`
	}
	name := r.Param("username")
	if !auth.ValidUsername(name) {
		return r.Fail(CodeNotFound, "no such user")
	}
	row, err := r.App.Queries().AdminUsersShow(r.Ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such user")
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, user(row))
}

// adminTarget finds the user of the route. It answers the request itself and returns nil when there
// is none.
func (r *Request) adminTarget(q *db.Queries) (*db.AdminUsersFindRow, error) {
	name := r.Param("username")
	if !auth.ValidUsername(name) {
		return nil, r.Fail(CodeNotFound, "no such user")
	}
	user, err := q.AdminUsersFind(r.Ctx, name)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, r.Fail(CodeNotFound, "no such user")
	}
	if err != nil {
		return nil, err
	}
	return &user, nil
}

func adminEditUser(r *Request, a admin) error {
	const expected = "expected username, display_name, about, accent or country"
	var body profileChanges
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, expected)
	}
	var fields []string
	for _, field := range []struct {
		name  string
		value *string
	}{
		{"username", body.Username}, {"display_name", body.DisplayName}, {"about", body.About}, {"accent", body.Accent}, {"country", body.Country},
	} {
		if field.value != nil {
			fields = append(fields, field.name)
		}
	}
	if len(fields) == 0 {
		return r.Fail(CodeInvalidRequest, expected)
	}
	user, err := r.adminTarget(r.App.Queries())
	if user == nil {
		return err
	}
	checked, err := r.checkProfile(body)
	if checked == nil {
		return err
	}
	if stored, err := r.writeProfile(user.ID, *checked, nil); err != nil || !stored {
		return err
	}
	// Under the name it has now, which is where it is found.
	name := user.Username
	if body.Username != nil {
		name = *body.Username
	}
	if err := a.record(r.Ctx, r.App.Queries(), "user.edit", name, new(strings.Join(fields, ", "))); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminRemoveProfileImage(picture profiles.Picture) func(*Request, admin) error {
	return adminRemoveFromProfile(string(picture), func(r *Request, q *db.Queries, userID int64) (int64, error) {
		return q.AdminUsersRemovePicture(r.Ctx, db.AdminUsersRemovePictureParams{UserID: userID, Kind: string(picture)})
	})
}

var adminRemovePins = adminRemoveFromProfile("pins", func(r *Request, q *db.Queries, userID int64) (int64, error) {
	return q.PinsClear(r.Ctx, userID)
})

var adminRemoveEras = adminRemoveFromProfile("eras", func(r *Request, q *db.Queries, userID int64) (int64, error) {
	return q.ErasClear(r.Ctx, userID)
})

// adminRemoveFromProfile is for what an admin can take off a profile. remove returns how many there were.
func adminRemoveFromProfile(what string, remove func(*Request, *db.Queries, int64) (int64, error)) func(*Request, admin) error {
	return func(r *Request, a admin) error {
		conn, err := r.App.Acquire(r.Ctx)
		if err != nil {
			return err
		}
		defer conn.Release()
		q := db.New(conn)
		user, err := r.adminTarget(q)
		if user == nil {
			return err
		}
		if user.Role != nil && a.role != adminOwner {
			return r.Fail(CodeForbidden, "only owners may do that to an admin")
		}
		removed, err := remove(r, q, user.ID)
		if err != nil {
			return err
		}
		if removed > 0 {
			if err := a.record(r.Ctx, q, "user."+what, user.Username, nil); err != nil {
				return err
			}
		}
		r.Status(http.StatusNoContent)
		return nil
	}
}

func suspendUser(r *Request, a admin) error {
	var body struct {
		Reason string `json:"reason" femme:"optional"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected reason")
	}
	reason := ""
	if strings.Trim(body.Reason, " \t\r\n") != "" {
		var ok bool
		if reason, ok = text.CleanLine(body.Reason, 200); !ok {
			return r.Fail(CodeInvalidRequest, "a reason is one line of at most 200 characters")
		}
	}
	return setSuspended(r, a, &reason)
}

func unsuspendUser(r *Request, a admin) error { return setSuspended(r, a, nil) }

// setSuspended hides the account when there is a reason, and nothing gets in with its tokens, which
// stay for when it comes back. Without one it is as it was before.
func setSuspended(r *Request, a admin, reason *string) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	found, err := r.adminTarget(db.New(conn))
	if found == nil {
		return err
	}
	id := found.ID
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	if err := holdForPrivacy(r.Ctx, q, id); err != nil {
		return err
	}
	// Again, now that nothing can change it, and by its id: the name may be someone else's by now.
	user, err := q.AdminUsersFindByID(r.Ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such user")
	}
	if err != nil {
		return err
	}
	// Two who suspend each other come one after the other, and the second one is an admin no more.
	still, err := q.AdminUsersStillAdmin(r.Ctx, db.AdminUsersStillAdminParams{ID: a.id, Role: string(a.role)})
	if err != nil {
		return err
	}
	if still != 1 {
		return r.Fail(CodeForbidden, "only admins may do that")
	}
	if user.ID == a.id {
		return r.Fail(CodeConflict, "you cannot suspend yourself")
	}
	if user.Role != nil && a.role != adminOwner {
		return r.Fail(CodeForbidden, "only owners may do that to an admin")
	}
	if reason != nil {
		if !user.IsSuspended {
			if err := writePrivacy(r.Ctx, q, id, true); err != nil {
				return err
			}
		}
		if err := q.AdminUsersSuspend(r.Ctx, db.AdminUsersSuspendParams{ID: id, Reason: *reason, IsPrivate: user.IsPrivate}); err != nil {
			return err
		}
		// Nobody else can lift what they are listening to off the site meanwhile.
		if err := q.AdminUsersStopPlaying(r.Ctx, id); err != nil {
			return err
		}
		if *reason == "" {
			reason = nil
		}
		if err := a.record(r.Ctx, q, "user.suspend", user.Username, reason); err != nil {
			return err
		}
	} else if user.IsSuspended {
		if err := writePrivacy(r.Ctx, q, id, *user.PrivateBefore); err != nil {
			return err
		}
		if err := q.AdminUsersUnsuspend(r.Ctx, id); err != nil {
			return err
		}
		if err := a.record(r.Ctx, q, "user.unsuspend", user.Username, nil); err != nil {
			return err
		}
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func adminSignOut(r *Request, a admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	user, err := r.adminTarget(db.New(conn))
	if user == nil {
		return err
	}
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	// As a password change does, so no token is made at the same time.
	if err := q.AdminUsersHold(r.Ctx, user.ID); err != nil {
		return err
	}
	if err := endAccess(r.Ctx, q, user.ID, 0); err != nil {
		return err
	}
	if err := a.record(r.Ctx, q, "user.sign_out", user.Username, nil); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

// makeReset makes a link for someone who forgot the password. The admin hands it over, and never
// learns the password.
func makeReset(r *Request, a admin) error {
	secret := auth.NewSecret()
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	user, err := r.adminTarget(q)
	if user == nil {
		return err
	}
	expiresAt, err := q.AdminUsersMakeReset(r.Ctx, db.AdminUsersMakeResetParams{UserID: user.ID, TokenHash: auth.TokenHash(secret)})
	if err != nil {
		return err
	}
	if err := a.record(r.Ctx, q, "user.reset", user.Username, nil); err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, struct {
		Token     string `json:"token"`
		ExpiresAt int64  `json:"expires_at"`
	}{hex.EncodeToString(secret[:]), expiresAt})
}

func adminDeleteUser(r *Request, a admin) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	user, err := r.adminTarget(db.New(conn))
	if user == nil {
		return err
	}
	if user.ID == a.id {
		return r.Fail(CodeConflict, "delete your own account in your settings")
	}
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	// As in deleteMe.
	if err := q.AccountsLockPrivacy(r.Ctx); err != nil {
		return err
	}
	deleted, err := q.AdminUsersDelete(r.Ctx, user.ID)
	if err != nil {
		return err
	}
	if deleted != 1 {
		return r.Fail(CodeConflict, "this is an admin, remove the role first")
	}
	if err := a.record(r.Ctx, q, "user.delete", user.Username, nil); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}
