package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
)

// Third-party apps and OAuth 2.0: the authorization code flow with PKCE (RFC 7636) and the
// device flow (RFC 8628). Apps are public clients: the `client_id` is the API key and there is no
// secret, so nothing has to be hidden inside a program or typed in by its users.

const (
	maxRedirectURIs     = 5
	codeLifetimeSeconds = 10 * 60
	pollIntervalSeconds = 5
	deviceGrant         = "urn:ietf:params:oauth:grant-type:device_code"
)

func (s *Server) oauthRoutes(router gin.IRoutes) {
	router.GET("/v1/me/apps", s.handle(listApps))
	router.POST("/v1/me/apps", s.handle(createApp))
	router.DELETE("/v1/me/apps/:id", s.handle(deleteApp))
	router.GET("/v1/apps/:client_id", s.handle(aboutApp))
	router.GET("/oauth/authorize", s.handle(startAuthorization))
	router.POST("/v1/me/oauth/authorize", s.handle(decideAuthorization))
	router.POST("/oauth/device_authorization", s.handle(startDevice))
	router.GET("/v1/me/oauth/device/:user_code", s.handle(showDevice))
	router.POST("/v1/me/oauth/device", s.handle(decideDevice))
	router.POST("/oauth/token", s.handle(issueToken))
	router.POST("/oauth/revoke", s.handle(revokeToken))
	router.GET("/v1/me/authorizations", s.handle(listAuthorizations))
	router.DELETE("/v1/me/authorizations/:client_id", s.handle(deleteAuthorization))
}

// oauthError answers in the error shape of RFC 6749, which OAuth libraries read.
func (r *Request) oauthError(code, description string) error {
	status := http.StatusBadRequest
	switch code {
	case "server_error":
		status = http.StatusInternalServerError
	case "temporarily_unavailable":
		status = http.StatusTooManyRequests
	}
	return r.JSON(status, struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}{code, description})
}

// failOAuth is for errors no handler answered.
func (r *Request) failOAuth(bad bool) error {
	if bad {
		return r.oauthError("invalid_request", "malformed percent escape")
	}
	return r.oauthError("server_error", "internal error")
}

func appExists(ctx context.Context, q *db.Queries, clientID string) (bool, error) {
	n, err := q.OauthAppExists(ctx, clientID)
	return n > 0, err
}

// findApp returns nil when there is no such app.
func findApp(ctx context.Context, q *db.Queries, clientID string) (*db.OauthFindAppRow, error) {
	// Client ids are hex, which also keeps bytes the database would reject out of the query.
	if _, ok := auth.ParseSecret(clientID); !ok {
		return nil, nil
	}
	client, err := q.OauthFindApp(ctx, clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &client, err
}

// validRedirectURI accepts `https`, a loopback address for programs on the user's machine, or a
// reverse-domain scheme for installed apps (RFC 8252). The domain dot rules out `javascript:` and
// `data:`.
func validRedirectURI(uri string) bool {
	if len(uri) > 500 {
		return false
	}
	for i := range len(uri) {
		if c := uri[i]; c <= ' ' || c >= 0x7f || c == '#' {
			return false
		}
	}
	if rest, ok := strings.CutPrefix(uri, "https://"); ok {
		return rest != ""
	}
	if _, _, ok := loopbackParts(uri); ok {
		return true
	}
	scheme, _, ok := strings.Cut(uri, ":")
	if !ok || scheme == "" {
		return false
	}
	for i := range len(scheme) {
		if c := scheme[i]; !compat.IsAlnum(c) && c != '.' && c != '-' && c != '+' {
			return false
		}
	}
	return compat.IsAlnum(scheme[0]) && !compat.IsDigit(scheme[0]) && strings.Contains(scheme, ".")
}

// loopbackParts is a loopback redirect URI without its port: what comes before and after it.
func loopbackParts(uri string) (host, rest string, ok bool) {
	for _, host := range []string{"http://127.0.0.1", "http://[::1]"} {
		rest, ok := strings.CutPrefix(uri, host)
		if !ok {
			continue
		}
		if port, ok := strings.CutPrefix(rest, ":"); ok {
			rest = strings.TrimLeft(port, "0123456789")
		}
		if rest != "" && rest[0] != '/' && rest[0] != '?' {
			return "", "", false
		}
		return host, rest, true
	}
	return "", "", false
}

func splitLines(text string) []string {
	return strings.FieldsFunc(text, func(c rune) bool { return c == '\n' })
}

// registered is an exact match, except that a loopback redirect may use any port.
func registered(redirectURIs, uri string) bool {
	if !validRedirectURI(uri) {
		return false
	}
	host, rest, loopback := loopbackParts(uri)
	return slices.ContainsFunc(splitLines(redirectURIs), func(known string) bool {
		if known == uri {
			return true
		}
		knownHost, knownRest, ok := loopbackParts(known)
		return ok && loopback && knownHost == host && knownRest == rest
	})
}

type uriParam struct {
	name  string
	value *string
}

// withParams returns uri with the non-nil parameters appended to its query.
func withParams(uri string, params ...uriParam) string {
	separator := "?"
	if strings.Contains(uri, "?") {
		separator = "&"
	}
	for _, param := range params {
		if param.value != nil {
			uri += separator + param.name + "=" + compat.Encode(*param.value)
			separator = "&"
		}
	}
	return uri
}

// validChallenge reports whether an S256 challenge is 32 bytes in unpadded base64url.
func validChallenge(challenge string) bool {
	if len(challenge) != 43 {
		return false
	}
	for i := range len(challenge) {
		if c := challenge[i]; !compat.IsAlnum(c) && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func verifierMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	digest := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(digest[:]) == challenge
}

// Developers.

// showsAsWritten reports whether valid UTF-8 has no control, zero-width or direction-changing code
// point, any of which could make one app's name look like another's on the consent page.
func showsAsWritten(name string) bool {
	return !strings.ContainsFunc(name, func(c rune) bool {
		return c <= 0x1f || c >= 0x7f && c <= 0x9f || c >= 0x200b && c <= 0x200f || c >= 0x2028 && c <= 0x202e ||
			c >= 0x2060 && c <= 0x2069 || c == 0xfeff
	})
}

type listedApp struct {
	ID           int64    `json:"id"`
	ClientID     string   `json:"client_id"`
	Name         string   `json:"name"`
	RedirectURIs []string `json:"redirect_uris"`
	CreatedAt    int64    `json:"created_at"`
}

func createApp(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	values := r.App.Values()
	if !values.Apps {
		return r.TurnedOff("new apps")
	}
	var body struct {
		Name         string   `json:"name"`
		RedirectURIs []string `json:"redirect_uris" femme:"optional"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected name and redirect_uris")
	}
	if body.Name == "" || len(body.Name) > 100 || !utf8.ValidString(body.Name) {
		return r.Fail(CodeInvalidRequest, "names are 1 to 100 bytes")
	}
	if !showsAsWritten(body.Name) {
		return r.Fail(CodeInvalidRequest, "names have no control or invisible characters")
	}
	if len(body.RedirectURIs) > maxRedirectURIs {
		return r.Fail(CodeInvalidRequest, "at most 5 redirect_uris")
	}
	for _, uri := range body.RedirectURIs {
		if !validRedirectURI(uri) {
			return r.Fail(CodeInvalidRequest, "redirect_uris are https, http://127.0.0.1 or a reverse-domain scheme, without a fragment")
		}
	}
	clientID := auth.NewKey()

	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	// Serializes this user's registrations so the limit holds.
	if err := q.OauthLockUser(r.Ctx, caller.UserID); err != nil {
		return err
	}
	created, err := q.OauthCreateApp(r.Ctx, db.OauthCreateAppParams{
		OwnerID: caller.UserID, Name: body.Name, ClientID: clientID,
		RedirectUris: strings.Join(body.RedirectURIs, "\n"), Most: int32(values.AppsPerUser),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeInvalidRequest, "at most %d apps per account", values.AppsPerUser)
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusCreated, listedApp{created.ID, clientID, body.Name, body.RedirectURIs, created.CreatedAt})
}

func listApps(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	rows, err := r.App.Queries().OauthApps(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	apps := make([]listedApp, len(rows))
	for i, row := range rows {
		apps[i] = listedApp{row.ID, row.ClientID, row.Name, splitLines(row.RedirectUris), row.CreatedAt}
	}
	return r.JSON(http.StatusOK, struct {
		Apps []listedApp `json:"apps"`
	}{apps})
}

func deleteApp(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	id, ok := r.ID("id")
	if !ok {
		return r.Fail(CodeNotFound, "no such app")
	}
	// Its tokens and pending approvals go with it.
	deleted, err := r.App.Queries().OauthDeleteApp(r.Ctx, db.OauthDeleteAppParams{ID: id, OwnerID: caller.UserID})
	if err != nil {
		return err
	}
	if deleted != 1 {
		return r.Fail(CodeNotFound, "no such app")
	}
	r.Status(http.StatusNoContent)
	return nil
}

// aboutApp is what the website shows before a user approves.
func aboutApp(r *Request) error {
	client, err := findApp(r.Ctx, r.App.Queries(), r.Param("client_id"))
	if err != nil {
		return err
	}
	if client == nil {
		return r.Fail(CodeNotFound, "no such app")
	}
	return r.JSON(http.StatusOK, struct {
		Name  string `json:"name"`
		Owner string `json:"owner"`
	}{client.Name, client.Owner})
}

// Authorization code flow.

// startAuthorization is where an app sends the user's browser. A bad client or redirect URI is
// answered here; other mistakes go back to the app; a good request moves to the website's consent
// page.
func startAuthorization(r *Request) error {
	web := r.App.Config.WebURL
	if web == "" {
		return r.oauthError("server_error", "no website is configured")
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	clientID, _ := query.Get("client_id")
	redirectURI, _ := query.Get("redirect_uri")
	client, err := findApp(r.Ctx, r.App.Queries(), clientID)
	if err != nil {
		return err
	}
	if client == nil {
		return r.oauthError("invalid_client", "unknown client_id")
	}
	if !registered(client.RedirectUris, redirectURI) {
		return r.oauthError("invalid_request", "redirect_uri is not registered for this app")
	}

	state := query.Ptr("state")
	scope, _ := query.Get("scope")
	challenge, _ := query.Get("code_challenge")
	responseType, _ := query.Get("response_type")
	method, _ := query.Get("code_challenge_method")
	_, known := auth.ParseScopes(scope)
	var mistake string
	switch {
	case responseType != "code":
		mistake = "unsupported_response_type"
	case !validChallenge(challenge) || method != "S256":
		mistake = "invalid_request"
	case !known:
		mistake = "invalid_scope"
	}

	location := ""
	if mistake != "" {
		location = withParams(redirectURI, uriParam{"error", &mistake}, uriParam{"state", state})
	} else {
		location = withParams(web+"/oauth/authorize", uriParam{"client_id", &clientID}, uriParam{"redirect_uri", &redirectURI},
			uriParam{"scope", &scope}, uriParam{"state", state}, uriParam{"code_challenge", &challenge})
	}
	r.Status(http.StatusFound)
	r.SetHeader("Location", location)
	return nil
}

type redirectTo struct {
	RedirectTo string `json:"redirect_to"`
}

// decideAuthorization is the website's answer for the signed-in user: where to send the browser next.
func decideAuthorization(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	var body struct {
		ClientID      string  `json:"client_id"`
		RedirectURI   string  `json:"redirect_uri"`
		Scope         string  `json:"scope" femme:"optional"`
		State         *string `json:"state"`
		CodeChallenge string  `json:"code_challenge"`
		Approve       bool    `json:"approve"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected client_id, redirect_uri, code_challenge and approve")
	}
	scopes, ok := auth.ParseScopes(body.Scope)
	if !ok {
		return r.Fail(CodeInvalidRequest, "unknown scope")
	}
	if !validChallenge(body.CodeChallenge) {
		return r.Fail(CodeInvalidRequest, "invalid code_challenge")
	}
	secret := auth.NewSecret()

	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	client, err := findApp(r.Ctx, db.New(conn), body.ClientID)
	if err != nil {
		return err
	}
	if client == nil {
		return r.Fail(CodeNotFound, "no such app")
	}
	if !registered(client.RedirectUris, body.RedirectURI) {
		return r.Fail(CodeInvalidRequest, "redirect_uri is not registered for this app")
	}
	if !body.Approve {
		return r.JSON(http.StatusOK, redirectTo{withParams(body.RedirectURI, uriParam{"error", new("access_denied")}, uriParam{"state", body.State})})
	}
	if err := db.New(conn).OauthForgetCodes(r.Ctx); err != nil {
		return err
	}
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	if works, err := auth.HoldToken(r.Ctx, q, *caller); err != nil {
		return err
	} else if !works {
		return r.SignedOut()
	}
	if err := q.OauthCreateCode(r.Ctx, db.OauthCreateCodeParams{
		CodeHash: auth.TokenHash(secret), AppID: client.ID, UserID: caller.UserID, RedirectUri: body.RedirectURI,
		CodeChallenge: body.CodeChallenge, Scope: scopes.String(), Seconds: codeLifetimeSeconds,
	}); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusOK, redirectTo{withParams(body.RedirectURI, uriParam{"code", new(hex.EncodeToString(secret[:]))}, uriParam{"state", body.State})})
}

// Device flow.

// userCodeAlphabet has no vowels, so codes spell no words, and nothing that reads like a digit
// (RFC 8628, 6.1).
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

const userCodeLength = 8

func newUserCode() string {
	code := make([]byte, 0, userCodeLength)
	for {
		var random [16]byte
		_, _ = rand.Read(random[:]) // never fails
		for _, b := range random {
			// Bytes from 240 up would favour the first letters.
			if b >= 240 {
				continue
			}
			code = append(code, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
			if len(code) == userCodeLength {
				return string(code)
			}
		}
	}
}

// normalizeUserCode is what a user typed, without dashes and spaces and in upper case.
func normalizeUserCode(text string) (string, bool) {
	code := make([]byte, 0, userCodeLength)
	for i := range len(text) {
		c := text[i]
		if c == '-' || c == ' ' {
			continue
		}
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if len(code) == userCodeLength || strings.IndexByte(userCodeAlphabet, c) < 0 {
			return "", false
		}
		code = append(code, c)
	}
	return string(code), len(code) == userCodeLength
}

func startDevice(r *Request) error {
	web := r.App.Config.WebURL
	if web == "" {
		return r.oauthError("server_error", "no website is configured")
	}
	fields, err := r.Form()
	if err != nil {
		return err
	}
	scope, _ := fields.Get("scope")
	scopes, ok := auth.ParseScopes(scope)
	if !ok {
		return r.oauthError("invalid_scope", "unknown scope")
	}
	secret, userCode := auth.NewSecret(), newUserCode()

	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	// Anyone may start one and each is a row.
	if count, err := auth.Hit(r.Ctx, q, "device:"+r.ClientIP(), 60*60); err != nil {
		return err
	} else if count > 30 {
		return r.oauthError("temporarily_unavailable", "too many sign-ins, try again later")
	}
	clientID, _ := fields.Get("client_id")
	client, err := findApp(r.Ctx, q, clientID)
	if err != nil {
		return err
	}
	if client == nil {
		return r.oauthError("invalid_client", "unknown client_id")
	}
	if err := q.OauthForgetDevices(r.Ctx); err != nil {
		return err
	}
	if err := q.OauthCreateDevice(r.Ctx, db.OauthCreateDeviceParams{
		DeviceCodeHash: auth.TokenHash(secret), UserCode: userCode, AppID: client.ID, Scope: scopes.String(), Seconds: codeLifetimeSeconds,
	}); err != nil {
		return err
	}

	shown := userCode[:4] + "-" + userCode[4:]
	r.SetHeader("Cache-Control", "no-store")
	return r.JSON(http.StatusOK, struct {
		DeviceCode              string `json:"device_code"`
		UserCode                string `json:"user_code"`
		VerificationURI         string `json:"verification_uri"`
		VerificationURIComplete string `json:"verification_uri_complete"`
		ExpiresIn               int    `json:"expires_in"`
		Interval                int    `json:"interval"`
	}{
		hex.EncodeToString(secret[:]), shown, web + "/oauth/device",
		withParams(web+"/oauth/device", uriParam{"user_code", &shown}), codeLifetimeSeconds, pollIntervalSeconds,
	})
}

// typedCode is the signed-in user's view of a typed code. Guesses are limited per user. It answers
// the request itself when it returns "".
func (r *Request) typedCode(q *db.Queries, userID int64, text string) (string, error) {
	count, err := auth.Hit(r.Ctx, q, "usercode:"+strconv.FormatInt(userID, 10), 15*60)
	if err != nil {
		return "", err
	}
	if count > 20 {
		return "", r.Fail(CodeRateLimited, "too many codes tried, try again later")
	}
	code, ok := normalizeUserCode(text)
	if !ok {
		return "", r.Fail(CodeNotFound, "no such code")
	}
	return code, nil
}

func showDevice(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	q := r.App.Queries()
	code, err := r.typedCode(q, caller.UserID, r.Param("user_code"))
	if code == "" {
		return err
	}
	row, err := q.OauthShowDevice(r.Ctx, code)
	if errors.Is(err, pgx.ErrNoRows) {
		return r.Fail(CodeNotFound, "no such code")
	}
	if err != nil {
		return err
	}
	return r.JSON(http.StatusOK, struct {
		Name  string `json:"name"`
		Owner string `json:"owner"`
		Scope string `json:"scope"`
	}(row))
}

func decideDevice(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	var body struct {
		UserCode string `json:"user_code"`
		Approve  bool   `json:"approve"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected user_code and approve")
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	code, err := r.typedCode(db.New(conn), caller.UserID, body.UserCode)
	if code == "" {
		return err
	}
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	if works, err := auth.HoldToken(r.Ctx, q, *caller); err != nil {
		return err
	} else if !works {
		return r.SignedOut()
	}
	updated, err := q.OauthDecideDevice(r.Ctx, db.OauthDecideDeviceParams{Approve: body.Approve, UserID: caller.UserID, UserCode: code})
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	if updated != 1 {
		return r.Fail(CodeNotFound, "no such code")
	}
	r.Status(http.StatusNoContent)
	return nil
}

// Tokens.

func issueToken(r *Request) error {
	r.SetHeader("Cache-Control", "no-store")
	fields, err := r.Form()
	if err != nil {
		return err
	}
	grantType, ok := fields.Get("grant_type")
	switch {
	case !ok:
		return r.oauthError("invalid_request", "grant_type is required")
	case grantType == "authorization_code":
		return exchangeCode(r, fields)
	case grantType == deviceGrant:
		return pollDevice(r, fields)
	}
	return r.oauthError("unsupported_grant_type", "use authorization_code or the device code grant")
}

func (r *Request) respondWithToken(token, scope string) error {
	return r.JSON(http.StatusOK, struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		Scope       string `json:"scope"`
	}{token, "Bearer", scope})
}

func exchangeCode(r *Request, fields compat.Values) error {
	text, _ := fields.Get("code")
	secret, ok := auth.ParseSecret(text)
	if !ok {
		return r.oauthError("invalid_grant", "unknown code")
	}
	clientID, _ := fields.Get("client_id")
	redirectURI, _ := fields.Get("redirect_uri")
	verifier, _ := fields.Get("code_verifier")

	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	// Deleting first makes the code single use, whether or not the rest is right.
	code, err := q.OauthTakeCode(r.Ctx, auth.TokenHash(secret))
	if errors.Is(err, pgx.ErrNoRows) {
		return r.oauthError("invalid_grant", "unknown or expired code")
	}
	if err != nil {
		return err
	}
	if code.ClientID != clientID || code.RedirectUri != redirectURI || !verifierMatches(verifier, code.CodeChallenge) {
		if err := tx.Commit(r.Ctx); err != nil {
			return err
		}
		return r.oauthError("invalid_grant", "client_id, redirect_uri or code_verifier does not match")
	}
	token, err := auth.CreateAppToken(r.Ctx, q, code.UserID, code.AppID, code.Scope)
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.respondWithToken(token, code.Scope)
}

func pollDevice(r *Request, fields compat.Values) error {
	text, _ := fields.Get("device_code")
	secret, ok := auth.ParseSecret(text)
	if !ok {
		return r.oauthError("invalid_grant", "unknown device_code")
	}
	clientID, _ := fields.Get("client_id")
	hash := auth.TokenHash(secret)

	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	// The row lock makes concurrent polls issue one token.
	device, err := q.OauthLockDevice(r.Ctx, db.OauthLockDeviceParams{Seconds: pollIntervalSeconds, DeviceCodeHash: hash})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if err != nil || device.ClientID != clientID {
		return r.oauthError("invalid_grant", "unknown device_code")
	}
	var refusal, description string
	switch {
	case device.Expired:
		refusal, description = "expired_token", "the code has expired"
	case device.Denied:
		refusal, description = "access_denied", "the user refused"
	case device.TooSoon:
		refusal, description = "slow_down", "poll less often"
	case device.UserID == nil:
		refusal, description = "authorization_pending", "the user has not answered yet"
	}
	if refusal != "" {
		if err := q.OauthDevicePolled(r.Ctx, hash); err != nil {
			return err
		}
		if err := tx.Commit(r.Ctx); err != nil {
			return err
		}
		return r.oauthError(refusal, description)
	}
	if err := q.OauthDeleteDevice(r.Ctx, hash); err != nil {
		return err
	}
	token, err := auth.CreateAppToken(r.Ctx, q, *device.UserID, device.AppID, device.Scope)
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.respondWithToken(token, device.Scope)
}

// revokeToken is RFC 7009: holding a token is enough to revoke it, and an unknown one is not an
// error.
func revokeToken(r *Request) error {
	fields, err := r.Form()
	if err != nil {
		return err
	}
	text, ok := fields.Get("token")
	if !ok {
		return r.oauthError("invalid_request", "token is required")
	}
	if secret, ok := auth.ParseSecret(text); ok {
		if err := r.App.Queries().OauthRevoke(r.Ctx, auth.TokenHash(secret)); err != nil {
			return err
		}
	}
	return r.JSON(http.StatusOK, struct{}{})
}

// Users.

func listAuthorizations(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	rows, err := r.App.Queries().OauthAuthorizations(r.Ctx, caller.UserID)
	if err != nil {
		return err
	}
	type authorization struct {
		ClientID  string `json:"client_id"`
		Name      string `json:"name"`
		Owner     string `json:"owner"`
		Scope     string `json:"scope"`
		CreatedAt int64  `json:"created_at"`
	}
	authorizations := make([]authorization, len(rows))
	for i, row := range rows {
		scopes, ok := auth.ParseScopes(row.Scopes)
		if !ok {
			return errors.New("UnknownScope") // every stored scope is one this server wrote
		}
		authorizations[i] = authorization{row.ClientID, row.Name, row.Owner, scopes.String(), row.CreatedAt}
	}
	return r.JSON(http.StatusOK, struct {
		Authorizations []authorization `json:"authorizations"`
	}{authorizations})
}

// deleteAuthorization takes back everything the user granted the app, including approvals not yet
// exchanged.
func deleteAuthorization(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	conn, err := r.App.Acquire(r.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	client, err := findApp(r.Ctx, db.New(conn), r.Param("client_id"))
	if err != nil {
		return err
	}
	if client == nil {
		return r.Fail(CodeNotFound, "no such authorization")
	}
	tx, err := conn.Begin(r.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	// Pending approvals first: an exchange under way holds its row until its token exists.
	codes, err := q.OauthRevokeCodes(r.Ctx, db.OauthRevokeCodesParams{AppID: client.ID, UserID: caller.UserID})
	if err != nil {
		return err
	}
	devices, err := q.OauthRevokeDevices(r.Ctx, db.OauthRevokeDevicesParams{AppID: client.ID, UserID: caller.UserID})
	if err != nil {
		return err
	}
	tokens, err := q.OauthRevokeTokens(r.Ctx, db.OauthRevokeTokensParams{AppID: client.ID, UserID: caller.UserID})
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	if codes+devices+tokens == 0 {
		return r.Fail(CodeNotFound, "no such authorization")
	}
	r.Status(http.StatusNoContent)
	return nil
}
