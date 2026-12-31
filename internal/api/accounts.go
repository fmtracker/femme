package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/profiles"
	"github.com/fmtracker/femme/internal/text"
)

func (s *Server) accountRoutes(router gin.IRoutes) {
	router.POST("/v1/auth/register", s.handle(register))
	router.POST("/v1/auth/login", s.handle(login))
	router.POST("/v1/auth/logout", s.handle(logout))
	router.POST("/v1/auth/reset", s.handle(resetPassword))
	router.GET("/v1/me", s.handle(showMe))
	router.PATCH("/v1/me", s.handle(updateMe))
	router.PUT("/v1/me/theme", s.handle(copyTheme))
	router.DELETE("/v1/me", s.handle(deleteMe))
	router.POST("/v1/me/password", s.handle(changePassword))
	router.GET("/v1/me/tokens", s.handle(listTokens))
	router.POST("/v1/me/tokens", s.handle(createToken))
	router.DELETE("/v1/me/tokens/:id", s.handle(deleteToken))
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type widgetJSON struct {
	Color      string              `json:"color"`
	Visualizer string              `json:"visualizer"`
	Background string              `json:"background"`
	Cover      bool                `json:"cover"`
	Client     bool                `json:"client"`
	Visibility profiles.Visibility `json:"visibility"`
}

type accountJSON struct {
	Username    string     `json:"username"`
	DisplayName *string    `json:"display_name"`
	Avatar      *string    `json:"avatar"`
	Banner      *string    `json:"banner"`
	Background  *string    `json:"background"`
	Blur        bool       `json:"background_blur"`
	Accent      *string    `json:"accent"`
	BannerColor *string    `json:"banner_color"`
	Country     *string    `json:"country"`
	Widget      widgetJSON `json:"widget"`
	IsPrivate   bool       `json:"is_private"`
	IsAdmin     bool       `json:"is_admin"`
	Role        *string    `json:"role"`
	CreatedAt   int64      `json:"created_at"`
}

type sessionJSON struct {
	Token string      `json:"token"`
	User  accountJSON `json:"user"`
}

func newAccountJSON(account db.AuthLoginRow) accountJSON {
	shown := profiles.VisibleToEveryone
	if account.WidgetHidden {
		shown = profiles.VisibleToMe
	}
	return accountJSON{
		Username:    account.Username,
		DisplayName: account.DisplayName,
		Avatar:      account.Avatar,
		Banner:      account.Banner,
		Background:  account.Background,
		Blur:        account.BackgroundBlur,
		Accent:      account.Accent,
		BannerColor: account.BannerColor,
		Country:     account.Country,
		Widget: widgetJSON{
			Color:      account.WidgetColor,
			Visualizer: account.WidgetVisualizer,
			Background: account.WidgetBackground,
			Cover:      account.WidgetCover,
			Client:     account.WidgetClient,
			Visibility: shown,
		},
		IsPrivate: account.IsPrivate,
		IsAdmin:   account.Role != nil,
		Role:      account.Role,
		CreatedAt: account.CreatedAt,
	}
}

const (
	usernameRule = "usernames are 2 to 32 letters, digits, _ or -"
	passwordRule = "passwords are 8 to 128 bytes"
)

// begin starts a transaction on a connection of its own. The caller defers done, which rolls back
// what was not committed and gives the connection back.
func (r *Request) begin() (tx pgx.Tx, done func(), err error) {
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return nil, nil, err
	}
	if tx, err = conn.Begin(r.Ctx); err != nil {
		conn.Release()
		return nil, nil, err
	}
	return tx, func() {
		_ = tx.Rollback(r.Ctx)
		conn.Release()
	}, nil
}

func register(r *Request) error {
	values := r.App.Values()
	if !values.SignUps {
		return r.Fail(CodeForbidden, "sign-ups are closed")
	}
	var body credentials
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected username and password")
	}
	if !auth.ValidUsername(body.Username) {
		return r.Fail(CodeInvalidRequest, usernameRule)
	}
	if !auth.ValidPassword(body.Password) {
		return r.Fail(CodeInvalidRequest, passwordRule)
	}

	count, err := auth.Hit(r.Ctx, r.App.Queries(), "register:"+r.ClientIP(), 60*60)
	if err != nil {
		return err
	}
	if uint32(count) > values.RegistrationsPerHour {
		return r.Fail(CodeRateLimited, "too many registrations, try again later")
	}

	hash := auth.HashPassword(r.App, body.Password)
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	account, err := q.AccountsRegister(r.Ctx, db.AccountsRegisterParams{
		Username: body.Username, UsernameKey: compat.Lower(body.Username), PasswordHash: hash,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeUsernameTaken, "that username is taken")
	}
	if err != nil {
		return err
	}
	token, err := auth.CreateToken(r.Ctx, q, account.ID, auth.TokenSession, nil)
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, sessionJSON{token.Text, newAccountJSON(db.AuthLoginRow(account))})
}

// checkPassword verifies the password. On failure it answers the request itself and returns nil.
func checkPassword(r *Request, username, password string, failure Code) (*db.AuthLoginRow, error) {
	account, err := auth.Login(r.Ctx, r.App, username, password, r.ClientIP())
	switch {
	case errors.Is(err, auth.ErrBadCredentials):
		return nil, r.Fail(failure, "wrong username or password")
	case errors.Is(err, auth.ErrRateLimited):
		return nil, r.Fail(CodeRateLimited, "too many failed attempts, try again later")
	case err != nil:
		return nil, err
	}
	return &account, nil
}

func login(r *Request) error {
	var body credentials
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected username and password")
	}
	account, err := checkPassword(r, body.Username, body.Password, CodeUnauthorized)
	if err != nil || account == nil {
		return err
	}
	// Only to whoever knows the password.
	if account.Suspended != nil {
		reason := *account.Suspended
		if reason != "" {
			reason = ": " + reason
		}
		return r.Fail(CodeForbidden, "this account is suspended%s", reason)
	}
	token, ok, err := auth.CreateLoginToken(r.Ctx, r.App.Queries(), *account, auth.TokenSession)
	if err != nil {
		return err
	}
	if !ok {
		return r.Fail(CodeUnauthorized, "wrong username or password")
	}
	return r.JSON(http.StatusOK, sessionJSON{token.Text, newAccountJSON(*account)})
}

func logout(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	if err := r.App.Queries().AccountsLogout(r.Ctx, caller.TokenID); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func respondWithAccount(r *Request, userID int64) error {
	q := r.App.Lookups()
	account, err := q.AccountsGet(r.Ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeUnauthorized, "account no longer exists")
	}
	if err != nil {
		return err
	}
	hasPlays, err := q.UsersHasPlays(r.Ctx, userID)
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		accountJSON
		HasPlays bool `json:"has_plays"`
	}{newAccountJSON(db.AuthLoginRow(account)), hasPlays})
}

func showMe(r *Request) error {
	caller, err := r.Require(auth.AccessIdentity)
	if err != nil || caller == nil {
		return err
	}
	return respondWithAccount(r, caller.UserID)
}

func updateMe(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	type widgetChanges struct {
		Color      *string              `json:"color"`
		Visualizer *profiles.Visualizer `json:"visualizer"`
		Background *profiles.Background `json:"background"`
		Cover      *bool                `json:"cover"`
		Client     *bool                `json:"client"`
		Visibility *profiles.Visibility `json:"visibility"`
	}
	type changes struct {
		IsPrivate   *bool          `json:"is_private"`
		Username    *string        `json:"username"`
		DisplayName *string        `json:"display_name"`
		About       *string        `json:"about"`
		Accent      *string        `json:"accent"`
		BannerColor *string        `json:"banner_color"`
		Blur        *bool          `json:"background_blur"`
		Country     *string        `json:"country"`
		Widget      *widgetChanges `json:"widget"`
		// Empty for the standard one.
		Layout *[]profiles.Placed `json:"layout"`
		Theme  *profiles.Theme    `json:"theme"`
	}
	var body changes
	if !r.Parse(&body) || body == (changes{}) {
		return r.Fail(CodeInvalidRequest, "expected is_private, username, display_name, about, accent, banner_color, background_blur, country, widget, layout or theme, which has font, corners, texture and cards")
	}
	checked, err := r.checkProfile(profileChanges{
		Username: body.Username, DisplayName: body.DisplayName, About: body.About, Accent: body.Accent, Country: body.Country,
	})
	if err != nil || checked == nil {
		return err
	}
	var bannerColor string
	if body.BannerColor != nil {
		var ok bool
		if bannerColor, ok = text.CleanColor(*body.BannerColor); !ok {
			return r.Fail(CodeInvalidRequest, colorRule)
		}
	}
	widget := body.Widget
	if widget != nil && widget.Color != nil && *widget.Color != "cover" && *widget.Color != "accent" {
		color, ok := text.CleanColor(*widget.Color)
		if !ok {
			return r.Fail(CodeInvalidRequest, colorRule)
		}
		widget.Color = &color
	}

	var layout []byte
	if body.Layout != nil {
		for i, block := range *body.Layout {
			if slices.ContainsFunc((*body.Layout)[:i], func(other profiles.Placed) bool { return other.Type == block.Type }) {
				return r.Fail(CodeInvalidRequest, "a block is on a profile once")
			}
		}
		if len(*body.Layout) > 0 {
			if layout, err = json.Marshal(*body.Layout); err != nil {
				return err
			}
		}
	}

	renames := r.App.Values().RenamesPerDay
	if written, err := r.writeProfile(caller.UserID, *checked, &renames); err != nil || !written {
		return err
	}
	q := r.App.Queries()
	if body.BannerColor != nil {
		if err := q.AccountsSetBannerColor(r.Ctx, db.AccountsSetBannerColorParams{UserID: caller.UserID, Color: bannerColor}); err != nil {
			return err
		}
	}
	if body.Blur != nil {
		if err := q.AccountsSetBackgroundBlur(r.Ctx, db.AccountsSetBackgroundBlurParams{ID: caller.UserID, Blur: *body.Blur}); err != nil {
			return err
		}
	}
	if widget != nil {
		var hidden *bool
		if widget.Visibility != nil {
			hidden = new(*widget.Visibility == profiles.VisibleToMe)
		}
		if err := q.AccountsSetWidget(r.Ctx, db.AccountsSetWidgetParams{
			ID: caller.UserID, Color: widget.Color, Visualizer: (*string)(widget.Visualizer), Background: (*string)(widget.Background),
			Cover: widget.Cover, Client: widget.Client, Hidden: hidden,
		}); err != nil {
			return err
		}
	}
	if body.Layout != nil {
		if err := q.AccountsSetLayout(r.Ctx, db.AccountsSetLayoutParams{ID: caller.UserID, Layout: layout}); err != nil {
			return err
		}
	}
	if body.Theme != nil {
		var theme []byte
		if *body.Theme != profiles.StandardTheme {
			if theme, err = json.Marshal(*body.Theme); err != nil {
				return err
			}
		}
		if err := q.AccountsSetTheme(r.Ctx, db.AccountsSetThemeParams{ID: caller.UserID, Theme: theme}); err != nil {
			return err
		}
	}
	if body.IsPrivate != nil {
		if err := setPrivacy(r, caller.UserID, *body.IsPrivate); err != nil {
			return err
		}
	}
	return respondWithAccount(r, caller.UserID)
}

// copyTheme gives the caller the look of someone else's profile, and keeps whose it was.
func copyTheme(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		From string `json:"from"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected from, the username of who has the theme")
	}
	q := r.App.Queries()
	other, err := findVisible(r.Ctx, q, body.From, caller)
	if err != nil {
		return err
	}
	if other == nil {
		return r.Fail(CodeNotFound, "no such user")
	}
	copied, err := q.AccountsCopyTheme(r.Ctx, db.AccountsCopyThemeParams{ID: caller.UserID, OtherID: other.ID})
	if err != nil {
		return err
	}
	if copied == 0 {
		return r.Fail(CodeInvalidRequest, "there is no theme of someone else to copy")
	}
	r.Status(http.StatusNoContent)
	return nil
}

const colorRule = "a color is like #58bfff, but not pure black or white"

// profileChanges is what a profile says about its user. Empty for none, and the accent `default`.
type profileChanges struct {
	Username    *string `json:"username"`
	DisplayName *string `json:"display_name"`
	About       *string `json:"about"`
	Accent      *string `json:"accent"`
	Country     *string `json:"country"`
}

// checkProfile returns the changes as they are stored. When one is not allowed it answers the
// request itself and returns nil.
func (r *Request) checkProfile(changes profileChanges) (*profileChanges, error) {
	if changes.Username != nil && !auth.ValidUsername(*changes.Username) {
		return nil, r.Fail(CodeInvalidRequest, usernameRule)
	}
	if changes.DisplayName != nil && *changes.DisplayName != "" {
		name, ok := profiles.CleanName(*changes.DisplayName)
		if !ok {
			return nil, r.Fail(CodeInvalidRequest, "display names are up to 50 characters, without hidden ones")
		}
		changes.DisplayName = &name
	}
	if changes.About != nil {
		longest := r.App.Values().AboutLength
		about, ok := text.CleanBlock(*changes.About, int(longest))
		if !ok {
			return nil, r.Fail(CodeInvalidRequest, "about is at most %d characters", longest)
		}
		changes.About = &about
	}
	if changes.Accent != nil && !slices.Contains([]string{"banner", "cover", "week"}, *changes.Accent) {
		accent, ok := "", true
		if *changes.Accent != "default" {
			accent, ok = text.CleanColor(*changes.Accent)
		}
		if !ok {
			return nil, r.Fail(CodeInvalidRequest, colorRule)
		}
		changes.Accent = &accent
	}
	if changes.Country != nil && *changes.Country != "" && !profiles.IsCountry(*changes.Country) {
		return nil, r.Fail(CodeInvalidRequest, "a country is a code of two capital letters, such as SE")
	}
	return &changes, nil
}

// writeProfile stores what checkProfile gave. When the username cannot be had it answers the request
// itself and returns false. Without renames a day there is no limit.
func (r *Request) writeProfile(userID int64, changes profileChanges, renames *uint32) (bool, error) {
	if changes.Username != nil {
		outcome, err := rename(r, userID, *changes.Username, renames)
		if err != nil {
			return false, err
		}
		switch outcome {
		case renameTaken:
			return false, r.Fail(CodeUsernameTaken, "that username is taken")
		case renameTooMany:
			return false, r.Fail(CodeRateLimited, "a username can change %d times a day, try again later", *renames)
		}
	}
	err := r.App.Queries().AccountsWriteProfile(r.Ctx, db.AccountsWriteProfileParams{
		ID: userID, DisplayName: changes.DisplayName, About: changes.About, Accent: changes.Accent, Country: changes.Country,
	})
	return err == nil, err
}

type renameOutcome string

const (
	renameDone    renameOutcome = "done"
	renameTaken   renameOutcome = "taken"
	renameTooMany renameOutcome = "too_many"
)

// rename changes the username. Everything else refers to a user by id. The old name is free for
// anyone at once.
func rename(r *Request, userID int64, name string, limit *uint32) (renameOutcome, error) {
	tx, done, err := r.begin()
	if err != nil {
		return "", err
	}
	defer done()
	q := db.New(tx)
	// The name it already has does not count.
	renamed, err := q.AccountsRename(r.Ctx, db.AccountsRenameParams{ID: userID, Username: name, UsernameKey: compat.Lower(name)})
	if failed, ok := errors.AsType[*pgconn.PgError](err); ok && failed.Code == "23505" {
		return renameTaken, nil
	}
	if err != nil {
		return "", err
	}
	if limit != nil && renamed == 1 {
		count, err := auth.Hit(r.Ctx, q, fmt.Sprintf("rename:%d", userID), 24*60*60)
		if err != nil {
			return "", err
		}
		if uint32(count) > *limit {
			return renameTooMany, nil
		}
	}
	return renameDone, tx.Commit(r.Ctx)
}

func setPrivacy(r *Request, userID int64, isPrivate bool) error {
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	if err := holdForPrivacy(r.Ctx, q, userID); err != nil {
		return err
	}
	// Suspended while this waited: hidden either way until that is lifted, and then as asked for here.
	suspended, err := q.AccountsSetPrivacyBefore(r.Ctx, db.AccountsSetPrivacyBeforeParams{ID: userID, IsPrivate: isPrivate})
	if err != nil {
		return err
	}
	if suspended == 0 {
		if err := writePrivacy(r.Ctx, q, userID, isPrivate); err != nil {
			return err
		}
	}
	return tx.Commit(r.Ctx)
}

// holdForPrivacy takes everyone whom a change of the user's privacy reaches, the user too. First in
// its transaction.
func holdForPrivacy(ctx context.Context, q *db.Queries, userID int64) error {
	// Waits for running refreshes and other privacy changes, before this takes any row lock.
	if err := q.AccountsLockPrivacy(ctx); err != nil {
		return err
	}
	// Everyone this changes, in one order with whoever else changes several users.
	return q.AccountsHoldForPrivacy(ctx, userID)
}

// writePrivacy stores the privacy. Turning private also withdraws the user from what others were
// computed to see.
func writePrivacy(ctx context.Context, q *db.Queries, userID int64, isPrivate bool) error {
	if err := q.AccountsSetPrivacy(ctx, db.AccountsSetPrivacyParams{ID: userID, IsPrivate: isPrivate}); err != nil {
		return err
	}
	if !isPrivate {
		return nil
	}
	return q.AccountsWithdraw(ctx, userID)
}

// endAccess ends all access to the account but that of the token keep; no token has the id 0.
func endAccess(ctx context.Context, q *db.Queries, userID, keep int64) error {
	// Someone may have approved something that is not a token yet, or hold a link to a new password.
	if err := q.AccountsEndCodes(ctx, userID); err != nil {
		return err
	}
	if err := q.AccountsEndDevices(ctx, &userID); err != nil {
		return err
	}
	if err := q.AccountsEndRequests(ctx, &userID); err != nil {
		return err
	}
	if err := q.AccountsEndResets(ctx, userID); err != nil {
		return err
	}
	// Players too, which read a private profile.
	return q.AccountsEndTokens(ctx, db.AccountsEndTokensParams{UserID: userID, Keep: keep})
}

// resetPassword sets the password with a link that an admin made.
func resetPassword(r *Request) error {
	var body struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected token and new_password")
	}
	if !auth.ValidPassword(body.NewPassword) {
		return r.Fail(CodeInvalidRequest, passwordRule)
	}
	const gone = "this link was used already or is too old"
	secret, ok := auth.ParseSecret(body.Token)
	if !ok {
		return r.Fail(CodeNotFound, gone)
	}
	token := auth.TokenHash(secret)

	// Before hashing, which is what costs.
	count, err := auth.Hit(r.Ctx, r.App.Queries(), "reset:"+r.ClientIP(), 15*60)
	if err != nil {
		return err
	}
	if count > 20 {
		return r.Fail(CodeRateLimited, "too many attempts, try again later")
	}
	works, err := r.App.Queries().AccountsResetWorks(r.Ctx, token)
	if err != nil {
		return err
	}
	if works != 1 {
		return r.Fail(CodeNotFound, gone)
	}
	hash := auth.HashPassword(r.App, body.NewPassword)

	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	// The user before the link, as when an admin replaces it. Of two at once, one finds it gone.
	owner, err := q.AccountsReset(r.Ctx, db.AccountsResetParams{TokenHash: token, PasswordHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, gone)
	}
	if err != nil {
		return err
	}
	used, err := q.AccountsUseReset(r.Ctx, token)
	if err != nil {
		return err
	}
	if used != 1 {
		return r.Fail(CodeNotFound, gone)
	}
	if err := endAccess(r.Ctx, q, owner, 0); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func changePassword(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected current_password and new_password")
	}
	if !auth.ValidPassword(body.NewPassword) {
		return r.Fail(CodeInvalidRequest, passwordRule)
	}
	account, err := checkPassword(r, caller.Username, body.CurrentPassword, CodeForbidden)
	if err != nil || account == nil {
		return err
	}
	hash := auth.HashPassword(r.App, body.NewPassword)
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	// Another change since the check wins, or whoever has the old password could undo it.
	changed, err := q.AccountsChangePassword(r.Ctx, db.AccountsChangePasswordParams{ID: caller.UserID, NewHash: hash, OldHash: account.PasswordHash})
	if err != nil {
		return err
	}
	if changed != 1 {
		return r.Fail(CodeForbidden, "wrong username or password")
	}
	if err := endAccess(r.Ctx, q, caller.UserID, caller.TokenID); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func deleteMe(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Password string `json:"password"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected password")
	}
	if account, err := checkPassword(r, caller.Username, body.Password, CodeForbidden); err != nil || account == nil {
		return err
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	// As in holdForPrivacy, before any row: this changes everyone who has the user's theme.
	if err := q.AccountsLockPrivacy(r.Ctx); err != nil {
		return err
	}
	// Every admin is locked, as when roles change.
	admins, err := q.AccountsHoldAdmins(r.Ctx)
	if err != nil {
		return err
	}
	others, owns := 0, false
	for _, admin := range admins {
		switch {
		case !admin.Active:
		case admin.ID == caller.UserID:
			owns = true
		default:
			others++
		}
	}
	if owns && others == 0 {
		return r.Fail(CodeConflict, "you are the only owner of this site, make someone else one first")
	}
	if err := q.AccountsDelete(r.Ctx, caller.UserID); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	r.Status(http.StatusNoContent)
	return nil
}

func listTokens(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	rows, err := r.App.Queries().AccountsTokens(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	type token struct {
		ID        int64   `json:"id"`
		Kind      string  `json:"kind"`
		Name      *string `json:"name"`
		CreatedAt int64   `json:"created_at"`
	}
	tokens := make([]token, len(rows))
	for i, row := range rows {
		tokens[i] = token(row)
	}
	return r.JSON(http.StatusOK, struct {
		Tokens []token `json:"tokens"`
	}{tokens})
}

func createToken(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	var body struct {
		Name string `json:"name"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected name")
	}
	if body.Name == "" || len(body.Name) > 100 || strings.IndexByte(body.Name, 0) >= 0 {
		return r.Fail(CodeInvalidRequest, "names are 1 to 100 bytes")
	}
	tx, done, err := r.begin()
	if err != nil {
		return err
	}
	defer done()
	q := db.New(tx)
	works, err := auth.HoldToken(r.Ctx, q, *caller)
	if err != nil {
		return err
	}
	if !works {
		return r.SignedOut()
	}
	token, err := auth.CreateToken(r.Ctx, q, caller.UserID, auth.TokenAPI, &body.Name)
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, struct {
		ID        int64          `json:"id"`
		Kind      auth.TokenKind `json:"kind"`
		Name      string         `json:"name"`
		CreatedAt int64          `json:"created_at"`
		Token     string         `json:"token"`
	}{token.ID, auth.TokenAPI, body.Name, token.CreatedAt, token.Text})
}

func deleteToken(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if err != nil || caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such token")
	}
	deleted, err := r.App.Queries().AccountsDeleteToken(r.Ctx, db.AccountsDeleteTokenParams{ID: id, UserID: caller.UserID})
	if err != nil {
		return err
	}
	if deleted != 1 {
		return r.Fail(CodeNotFound, "no such token")
	}
	r.Status(http.StatusNoContent)
	return nil
}
