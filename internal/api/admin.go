package api

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"math"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/settings"
)

// What only admins may do. `femme admin <username>` makes the first owner. Moderators look after
// content and suspensions; everything else is for owners. Nobody sees what a private user plays.
func (s *Server) adminRoutes(router gin.IRoutes) {
	router.GET("/v1/admin/overview", s.admins(adminModerator, adminOverview))
	router.GET("/v1/admin/admins", s.admins(adminOwner, listAdmins))
	router.PUT("/v1/admin/admins/:username", s.admins(adminOwner, setAdmin))
	router.DELETE("/v1/admin/admins/:username", s.admins(adminOwner, removeAdmin))
	router.GET("/v1/admin/settings", s.admins(adminOwner, listSettings))
	router.PATCH("/v1/admin/settings", s.admins(adminOwner, changeSettings))
	router.GET("/v1/admin/log", s.admins(adminOwner, listAdminLog))
	s.adminUserRoutes(router)
	s.adminContentRoutes(router)
	s.adminMusicRoutes(router)
}

type adminRole string

const (
	adminModerator adminRole = "moderator"
	adminOwner     adminRole = "owner"
)

// Names lists the roles in the order bodies may number them.
func (adminRole) Names() []string { return []string{"moderator", "owner"} }

type admin struct {
	id       int64
	username string
	role     adminRole
}

// admins runs h for a caller that has at least the role least, and refuses everyone else.
func (s *Server) admins(least adminRole, h func(*Request, admin) error) gin.HandlerFunc {
	return s.handle(func(r *Request) error {
		caller, err := r.Require(auth.AccessSession)
		if caller == nil {
			return err
		}
		role, err := r.App.Queries().AdminRole(r.Ctx, caller.UserID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if role == nil {
			return r.Fail(CodeForbidden, "only admins may do that")
		}
		has := adminRole(*role)
		if has != adminOwner && least != adminModerator {
			return r.Fail(CodeForbidden, "only owners may do that")
		}
		return h(r, admin{id: caller.UserID, username: caller.Username, role: has})
	})
}

// record remembers what an admin did, best in the transaction that did it.
func (a admin) record(ctx context.Context, q *db.Queries, action, target string, detail *string) error {
	return q.AdminRecord(ctx, db.AdminRecordParams{Admin: a.username, Action: action, Target: &target, Detail: detail})
}

// adminID is the `:id` of the route; nothing has the id 0.
func (r *Request) adminID() int64 {
	id, ok := r.ID("id")
	if !ok {
		return 0
	}
	return id
}

// adminPage is one page of a list, newest first.
type adminPage struct {
	q      string
	before int64
	limit  int64
}

// adminPage reads the query. It answers the request itself and returns nil when the query is wrong.
func (r *Request) adminPage() (*adminPage, error) {
	query, err := r.Query()
	if err != nil {
		return nil, err
	}
	q, _ := query.Get("q")
	if len(q) > 200 || !utf8.ValidString(q) || strings.Contains(q, "\x00") {
		return nil, r.Fail(CodeInvalidRequest, "q is at most 200 bytes of text")
	}
	limit, ok := intParam(query.Ptr("limit"), 50, 1, 100)
	if !ok {
		return nil, r.Fail(CodeInvalidRequest, "limit is 1 to 100")
	}
	before, ok := intParam(query.Ptr("before"), math.MaxInt64, 1, math.MaxInt64)
	if !ok {
		return nil, r.Fail(CodeInvalidRequest, "invalid cursor")
	}
	return &adminPage{q: q, before: before, limit: limit}, nil
}

// sendPage answers with rows, asked for with one more than the limit, and says where the next page
// begins. item gives the id of a row and how it is shown.
func sendPage[Row, Item any](r *Request, page *adminPage, rows []Row, item func(Row) (int64, Item)) error {
	var answer struct {
		Items []Item `json:"items"`
		Next  *int64 `json:"next"`
	}
	for i, row := range rows {
		if int64(i) == page.limit {
			break
		}
		id, shown := item(row)
		answer.Items = append(answer.Items, shown)
		if int64(len(rows)) > page.limit {
			answer.Next = &id
		}
	}
	return r.JSON(http.StatusOK, answer)
}

type adminCounts struct {
	Users              int64 `json:"users"`
	NewUsers           int64 `json:"new_users"`
	Suspended          int64 `json:"suspended"`
	ActiveUsers        int64 `json:"active_users"`
	ListeningNow       int64 `json:"listening_now"`
	PlaysDay           int64 `json:"plays_day"`
	PlaysWeek          int64 `json:"plays_week"`
	LookupsWaiting     int64 `json:"lookups_waiting"`
	ImportsWaiting     int64 `json:"imports_waiting"`
	ImportsFailed      int64 `json:"imports_failed"`
	Connections        int64 `json:"connections"`
	ConnectionsFailing int64 `json:"connections_failing"`
	DatabaseBytes      int64 `json:"database_bytes"`
	WorkerRunning      bool  `json:"worker_running"`
}

// adminEnvironment is only whether they are set: the values stay on the server.
type adminEnvironment struct {
	ConnectionsKey    bool `json:"connections_key"`
	Bucket            bool `json:"bucket"`
	MusicbrainzMirror bool `json:"musicbrainz_mirror"`
	PublicURL         bool `json:"public_url"`
	WebURL            bool `json:"web_url"`
	TrustProxy        bool `json:"trust_proxy"`
}

func adminOverview(r *Request, _ admin) error {
	row, err := r.App.Queries().AdminOverview(r.Ctx)
	if err != nil {
		return err
	}
	c := r.App.Config
	return r.JSON(http.StatusOK, struct {
		adminCounts
		Environment adminEnvironment `json:"environment"`
	}{adminCounts(row), adminEnvironment{
		ConnectionsKey:    c.ConnectionsKey != nil,
		Bucket:            c.S3 != nil,
		MusicbrainzMirror: c.MBMirrorURL != "",
		PublicURL:         c.PublicURL != "",
		WebURL:            c.WebURL != "",
		TrustProxy:        c.TrustProxy,
	}})
}

func listAdmins(r *Request, _ admin) error {
	type item struct {
		Username    string  `json:"username"`
		DisplayName *string `json:"display_name"`
		Avatar      *string `json:"avatar"`
		Role        *string `json:"role"`
	}
	rows, err := r.App.Queries().AdminList(r.Ctx)
	if err != nil {
		return err
	}
	var answer struct {
		Items []item `json:"items"`
	}
	for _, row := range rows {
		answer.Items = append(answer.Items, item(row))
	}
	return r.JSON(http.StatusOK, answer)
}

func setAdmin(r *Request, a admin) error {
	var body struct {
		Role adminRole `json:"role"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected role, which is owner or moderator")
	}
	return changeRole(r, a, &body.Role)
}

func removeAdmin(r *Request, a admin) error { return changeRole(r, a, nil) }

// changeRole gives a user a role, or takes it away when role is nil.
func changeRole(r *Request, a admin, role *adminRole) error {
	name := r.Param("username")
	if !auth.ValidUsername(name) {
		return r.Fail(CodeNotFound, "no such user")
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	// Every admin is locked, so two who remove each other cannot leave none.
	held, err := q.AdminHoldAll(r.Ctx, name)
	if err != nil {
		return err
	}
	owners, allowed := 0, false
	var user *db.AdminHoldAllRow
	for i, one := range held {
		// One who is suspended cannot act, so does not keep the site from being without an owner.
		owns := ownsSite(one) && !one.Suspended
		if owns {
			owners++
		}
		if one.ID == a.id {
			allowed = owns
		}
		if one.Wanted {
			user = &held[i]
		}
	}
	if !allowed {
		return r.Fail(CodeForbidden, "only owners may do that")
	}
	if user == nil {
		return r.Fail(CodeNotFound, "no such user")
	}
	if ownsSite(*user) && !user.Suspended && (role == nil || *role != adminOwner) && owners == 1 {
		return r.Fail(CodeConflict, "the last owner cannot be removed")
	}
	if role != nil && user.Suspended {
		return r.Fail(CodeConflict, "a suspended account cannot be an admin")
	}
	action := "admin.remove"
	if role != nil {
		action = "admin.add"
	}
	changed, err := q.AdminSetRole(r.Ctx, db.AdminSetRoleParams{ID: user.ID, Role: (*string)(role)})
	if err != nil {
		return err
	}
	if changed == 1 {
		if err := a.record(r.Ctx, q, action, user.Username, (*string)(role)); err != nil {
			return err
		}
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func ownsSite(user db.AdminHoldAllRow) bool {
	return user.Role != nil && adminRole(*user.Role) == adminOwner
}

func listSettings(r *Request, _ admin) error {
	items, err := settings.List(r.Ctx, r.App.Queries(), r.App.Config)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		Items []settings.Item `json:"items"`
	}{items})
}

type settingChange struct {
	key   string
	value jsontext.Value
}

// settingChanges is an object of settings, in the order it was written.
type settingChanges []settingChange

// DecodeFrom reads the object. No name may repeat, at any depth.
func (c *settingChanges) DecodeFrom(outer *jsontext.Decoder) error {
	raw, err := outer.ReadValue()
	if err != nil {
		return err
	}
	if raw.Kind() != '{' {
		return compat.ErrJSON
	}
	d := jsontext.NewDecoder(bytes.NewReader(raw.Clone()))
	if _, err := d.ReadToken(); err != nil {
		return err
	}
	for d.PeekKind() != '}' {
		name, err := d.ReadToken()
		if err != nil {
			return err
		}
		key := name.String()
		value, err := d.ReadValue()
		if err != nil {
			return err
		}
		*c = append(*c, settingChange{key, value.Clone()})
	}
	return nil
}

func changeSettings(r *Request, a admin) error {
	var body struct {
		Changes settingChanges `json:"changes"`
	}
	if !r.Parse(&body) || len(body.Changes) == 0 {
		return r.Fail(CodeInvalidRequest, "expected changes, an object of settings")
	}
	// All of them are checked before one is stored.
	stored := make([]*string, len(body.Changes)) // nil for the default
	for i, change := range body.Changes {
		if !settings.IsKey(change.key) {
			return r.Fail(CodeInvalidRequest, "an unknown setting cannot have that value")
		}
		if change.value.Kind() == 'n' {
			continue
		}
		value, ok := settings.Encode(change.key, change.value)
		if !ok {
			return r.Fail(CodeInvalidRequest, "%s cannot have that value", change.key)
		}
		stored[i] = &value
	}
	if err := storeSettings(r, a, body.Changes, stored); err != nil {
		return err
	}
	// Here at once. Other processes look within seconds.
	if err := r.App.Settings.Read(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func storeSettings(r *Request, a admin, changes settingChanges, stored []*string) error {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(r.Ctx) }()
	q := db.New(tx)
	// In one order, so two of these at once cannot deadlock.
	if err := q.AdminLockSettings(r.Ctx); err != nil {
		return err
	}
	for i, change := range changes {
		var changed int64
		detail := "default"
		if stored[i] == nil {
			changed, err = q.AdminResetSetting(r.Ctx, change.key)
		} else {
			detail = *stored[i]
			changed, err = q.AdminStoreSetting(r.Ctx, db.AdminStoreSettingParams{Key: change.key, Value: detail})
		}
		if err != nil {
			return err
		}
		if changed == 1 {
			if err := a.record(r.Ctx, q, "setting.change", change.key, &detail); err != nil {
				return err
			}
		}
	}
	return tx.Commit(r.Ctx)
}

func listAdminLog(r *Request, _ admin) error {
	type item struct {
		ID     int64   `json:"id"`
		At     int64   `json:"at"`
		Admin  string  `json:"admin"`
		Action string  `json:"action"`
		Target *string `json:"target"`
		Detail *string `json:"detail"`
	}
	page, err := r.adminPage()
	if page == nil {
		return err
	}
	rows, err := r.App.Queries().AdminLog(r.Ctx, db.AdminLogParams{Before: page.before, Most: page.limit + 1})
	if err != nil {
		return err
	}
	return sendPage(r, page, rows, func(row db.AdminLogRow) (int64, item) { return row.ID, item(row) })
}
