package api

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/corrections"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/loves"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/text"
)

// The Last.fm 2.0 methods players use to sign in and scrobble. lastfm_reads.go has the reads.
//
// Any `api_key` and `api_sig` are accepted: players ship with Last.fm's own key and secret,
// which we cannot know. The secret session key `sk` is what authenticates a user.

const maxBatch = 50

func (s *Server) lastfmRoutes(router gin.IRoutes) {
	router.GET("/2.0", s.handle(handleLastfm))
	router.POST("/2.0", s.handle(handleLastfm))
	router.GET("/api/auth", s.handle(redirectToWebsite))
	router.POST("/v1/me/lastfm/approve", s.handle(approveLastfm))
	router.POST("/v1/me/lastfm/authorize", s.handle(authorizeLastfm))
}

// lastfmFailure is an error number of Last.fm.
type lastfmFailure int

const (
	lastfmUnknownMethod    lastfmFailure = 3
	lastfmBadCredentials   lastfmFailure = 4
	lastfmMissingParameter lastfmFailure = 6
	lastfmBadSession       lastfmFailure = 9
	lastfmMissingAPIKey    lastfmFailure = 10
	lastfmNotApproved      lastfmFailure = 14
	lastfmTokenExpired     lastfmFailure = 15
	lastfmInternal         lastfmFailure = 16
	lastfmRateLimited      lastfmFailure = 29
)

func (f lastfmFailure) status() int {
	switch f {
	case lastfmBadCredentials, lastfmBadSession, lastfmNotApproved, lastfmTokenExpired:
		return http.StatusForbidden
	case lastfmInternal:
		return http.StatusServiceUnavailable
	}
	return http.StatusBadRequest
}

// lastfmCall is one call of a method.
type lastfmCall struct {
	*Request
	asJSON bool
	form   compat.Values // of a POST
}

// param is a parameter from the POST body, or else the query string.
func (c *lastfmCall) param(name string) (*string, error) {
	if value := c.form.Ptr(name); value != nil {
		return value, nil
	}
	query, err := c.Query()
	return query.Ptr(name), err
}

// text is param with "" for a missing one.
func (c *lastfmCall) text(name string) (string, error) {
	value, err := c.param(name)
	if value == nil {
		return "", err
	}
	return *value, err
}

func (c *lastfmCall) fail(failure lastfmFailure, message string) error {
	return c.writeLastfmFailure(c.asJSON, failure, message)
}

const (
	xmlType        = "text/xml; charset=UTF-8"
	xmlDeclaration = "<?xml version='1.0' encoding='utf-8'?>\n"
)

// ok answers with one named value, or none: the JSON body, or the elements inside `<lfm>`.
func (c *lastfmCall) ok(answer map[string]any) error {
	if c.asJSON {
		return c.JSON(http.StatusOK, answer)
	}
	var out bytes.Buffer
	out.WriteString(xmlDeclaration + "<lfm status=\"ok\">\n")
	for name, value := range answer {
		writeElement(&out, name, reflect.ValueOf(value), 1)
	}
	out.WriteString("</lfm>\n")
	c.Bytes(http.StatusOK, xmlType, out.Bytes())
	return nil
}

// writeElement writes a value shaped for JSON. Last.fm's JSON is its XML with attributes under
// `@attr`, or beside `#text` in an element that has text, so such a value says everything the XML
// needs. The Go names of those two fields are Attr and Text.
func writeElement(out *bytes.Buffer, name string, value reflect.Value, depth int) {
	switch value.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !value.IsNil() {
			writeElement(out, name, value.Elem(), depth)
		}
		return
	case reflect.Slice:
		for i := range value.Len() {
			writeElement(out, name, value.Index(i), depth)
		}
		return
	}
	indent := strings.Repeat("  ", depth)
	out.WriteString(indent + "<" + name)
	if value.Kind() != reflect.Struct {
		out.WriteString(">" + escapeXML(fmt.Sprint(value)))
	} else if content := value.FieldByName("Text"); content.IsValid() {
		writeAttributes(out, value)
		out.WriteString(">" + escapeXML(content.String()))
	} else {
		if attributes := reflect.Indirect(value.FieldByName("Attr")); attributes.IsValid() {
			writeAttributes(out, attributes)
		}
		out.WriteString(">\n")
		for name, field := range jsonFields(value) {
			if name != "@attr" {
				writeElement(out, name, field, depth+1)
			}
		}
		out.WriteString(indent)
	}
	out.WriteString("</" + name + ">\n")
}

func writeAttributes(out *bytes.Buffer, value reflect.Value) {
	for name, field := range jsonFields(value) {
		if name != "#text" {
			out.WriteString(" " + name + "=\"" + escapeXML(fmt.Sprint(field)) + "\"")
		}
	}
}

// jsonFields are the fields of a struct with their names in JSON.
func jsonFields(value reflect.Value) iter.Seq2[string, reflect.Value] {
	return func(yield func(string, reflect.Value) bool) {
		for i := range value.NumField() {
			name, _, _ := strings.Cut(value.Type().Field(i).Tag.Get("json"), ",")
			if !yield(name, value.Field(i)) {
				return
			}
		}
	}
}

var xmlEscapes = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;",
	// XML forbids U+FFFE and U+FFFF even escaped.
	"\ufffe", "\ufffd", "\uffff", "\ufffd")

func escapeXML(text string) string { return xmlEscapes.Replace(text) }

func (r *Request) writeLastfmFailure(asJSON bool, failure lastfmFailure, message string) error {
	if asJSON {
		return r.JSON(failure.status(), struct {
			Error   lastfmFailure `json:"error"`
			Message string        `json:"message"`
		}{failure, message})
	}
	r.Bytes(failure.status(), xmlType, fmt.Appendf(nil, "%s<lfm status=\"failed\">\n  <error code=\"%d\">%s</error>\n</lfm>\n",
		xmlDeclaration, failure, escapeXML(message)))
	return nil
}

// failLastfm is for errors no handler answered. Players retry error 16.
func (r *Request) failLastfm(bad bool) error {
	// A query that cannot be parsed may be why we are here.
	query, err := r.Query()
	format, _ := query.Get("format")
	asJSON := err == nil && format == "json"
	if bad {
		return r.writeLastfmFailure(asJSON, lastfmMissingParameter, "malformed parameters")
	}
	return r.writeLastfmFailure(asJSON, lastfmInternal, "temporary error, please try again")
}

// lastfmMethods are the methods that change something.
var lastfmMethods = map[string]func(*lastfmCall) error{
	"auth.gettoken":          (*lastfmCall).getToken,
	"auth.getsession":        (*lastfmCall).getSession,
	"auth.getmobilesession":  (*lastfmCall).getMobileSession,
	"track.updatenowplaying": (*lastfmCall).updateNowPlaying,
	"track.removenowplaying": (*lastfmCall).removeNowPlaying,
	"track.scrobble":         (*lastfmCall).scrobble,
	"track.love":             func(c *lastfmCall) error { return c.love(true) },
	"track.unlove":           func(c *lastfmCall) error { return c.love(false) },
}

func handleLastfm(r *Request) error {
	c := &lastfmCall{Request: r}
	if r.Method() == http.MethodPost {
		form, err := r.Form()
		if err != nil {
			return err
		}
		c.form = form
	}
	format, err := c.text("format")
	if err != nil {
		return err
	}
	c.asJSON = compat.Lower(format) == "json"
	name, err := c.param("method")
	if err != nil {
		return err
	}
	if name == nil {
		return c.fail(lastfmMissingParameter, "method is required")
	}
	lower := compat.Lower(*name)
	method := lastfmMethods[lower]
	if method == nil && !isLastfmRead(lower) {
		return c.fail(lastfmUnknownMethod, "no method with that name")
	}
	apiKey, err := c.text("api_key")
	if err != nil {
		return err
	}
	if apiKey == "" {
		return c.fail(lastfmMissingAPIKey, "api_key is required")
	}
	if method == nil {
		return c.read(lower)
	}
	if lower != "auth.gettoken" && lower != "auth.getsession" && r.Method() != http.MethodPost {
		return c.fail(lastfmUnknownMethod, "this method needs POST")
	}
	return method(c)
}

// validAPIKey reports whether the database can keep it with a request token.
func validAPIKey(key string) bool {
	return key != "" && len(key) <= 200 && utf8.ValidString(key) && !strings.Contains(key, "\x00")
}

func (c *lastfmCall) getToken() error {
	apiKey, err := c.text("api_key")
	if err != nil {
		return err
	}
	if !validAPIKey(apiKey) {
		return c.fail(lastfmMissingAPIKey, "invalid api_key")
	}
	secret := auth.NewSecret()
	conn, err := c.App.Acquire(c.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	// Anyone may ask for one and each is a row.
	if count, err := auth.Hit(c.Ctx, q, "gettoken:"+c.ClientIP(), 60*60); err != nil {
		return err
	} else if count > 30 {
		return c.fail(lastfmRateLimited, "too many token requests, try again later")
	}
	if err := q.LastfmForgetRequests(c.Ctx); err != nil {
		return err
	}
	if err := q.LastfmStartRequest(c.Ctx, db.LastfmStartRequestParams{TokenHash: auth.TokenHash(secret), ApiKey: apiKey}); err != nil {
		return err
	}
	return c.ok(map[string]any{"token": hex.EncodeToString(secret[:])})
}

func (c *lastfmCall) writeSession(username, key string) error {
	return c.ok(map[string]any{"session": struct {
		Name       string `json:"name"`
		Key        string `json:"key"`
		Subscriber int    `json:"subscriber"`
	}{Name: username, Key: key}})
}

func (c *lastfmCall) getSession() error {
	apiKey, err := c.text("api_key")
	if err != nil {
		return err
	}
	token, err := c.param("token")
	if err != nil {
		return err
	}
	if token == nil {
		return c.fail(lastfmMissingParameter, "token is required")
	}
	secret, ok := auth.ParseSecret(*token)
	if !ok {
		return c.fail(lastfmBadCredentials, "unknown token")
	}
	hash := auth.TokenHash(secret)

	conn, err := c.App.Acquire(c.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	tx, err := conn.Begin(c.Ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(c.Ctx)
	q := db.New(tx)
	// Deleting first makes the exchange single use.
	owner, err := q.LastfmTakeRequest(c.Ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.Rollback(c.Ctx); err != nil {
			return err
		}
		expired, err := db.New(conn).LastfmRequestExpired(c.Ctx, hash)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return c.fail(lastfmBadCredentials, "unknown token")
		case err != nil:
			return err
		case expired:
			return c.fail(lastfmTokenExpired, "this token has expired")
		}
		return c.fail(lastfmNotApproved, "this token has not been approved")
	}
	if err != nil {
		return err
	}
	// A callback address can leak its token, but it does not carry the key. A wrong key uses the token up.
	if owner.ApiKey != apiKey {
		if err := tx.Commit(c.Ctx); err != nil {
			return err
		}
		return c.fail(lastfmBadCredentials, "this token belongs to another api_key")
	}
	session, err := auth.CreateToken(c.Ctx, q, owner.ID, auth.TokenLastfm, nil)
	if err != nil {
		return err
	}
	if err := tx.Commit(c.Ctx); err != nil {
		return err
	}
	return c.writeSession(owner.Username, session.Text)
}

func (c *lastfmCall) getMobileSession() error {
	username, err := c.param("username")
	if err != nil {
		return err
	}
	if username == nil {
		return c.fail(lastfmMissingParameter, "username is required")
	}
	password, err := c.param("password")
	if err != nil {
		return err
	}
	if password == nil {
		return c.fail(lastfmMissingParameter, "password is required")
	}
	account, err := auth.Login(c.Ctx, c.App, *username, *password, c.ClientIP())
	switch {
	case errors.Is(err, auth.ErrBadCredentials):
		return c.fail(lastfmBadCredentials, "wrong username or password")
	case errors.Is(err, auth.ErrRateLimited):
		return c.fail(lastfmRateLimited, "too many failed attempts, try again later")
	case err != nil:
		return err
	}
	session, ok, err := auth.CreateLoginToken(c.Ctx, c.App.Queries(), account, auth.TokenLastfm)
	if err != nil {
		return err
	}
	if !ok {
		return c.fail(lastfmBadCredentials, "wrong username or password")
	}
	return c.writeSession(account.Username, session.Text)
}

// session is the user the session key `sk` belongs to; it answers the request itself when there is
// none and returns nil.
func (c *lastfmCall) session() (*auth.Identity, error) {
	key, err := c.param("sk")
	if err != nil {
		return nil, err
	}
	if key == nil {
		return nil, c.fail(lastfmBadSession, "sk is required")
	}
	caller, err := auth.Authenticate(c.Ctx, c.App.Queries(), *key)
	if err != nil {
		return nil, err
	}
	if caller == nil {
		return nil, c.fail(lastfmBadSession, "invalid session key, please re-authenticate")
	}
	if !caller.Allows(auth.AccessScrobble) {
		return nil, c.fail(lastfmBadSession, "this session key may not scrobble")
	}
	return caller, nil
}

// parseSeconds reads whole seconds. Some players send fractions (`1797925659.4576037`), which are
// dropped.
func parseSeconds(text string) (int64, bool) {
	whole, fraction, _ := strings.Cut(text, ".")
	for i := range len(fraction) {
		if !compat.IsDigit(fraction[i]) {
			return 0, false
		}
	}
	return compat.ParseInt(whole, 64)
}

// submission is the track parameters of one play, or nil when artist or track is missing; suffix is
// "" or "[i]".
func (c *lastfmCall) submission(suffix string, listenedAt int64) (*catalog.Submission, error) {
	// `mbid` is a track id, not the recording id we store, so it is ignored.
	var values [5]*string
	for i, name := range []string{"duration", "artist", "track", "album", "albumArtist"} {
		var err error
		if values[i], err = c.param(name + suffix); err != nil {
			return nil, err
		}
	}
	duration, artist, title := values[0], values[1], values[2]
	if artist == nil || title == nil {
		return nil, nil
	}
	item := &catalog.Submission{
		Artist: *artist, Title: *title, Album: values[3], AlbumArtist: values[4], ListenedAt: listenedAt, Rule: catalog.RuleClient,
	}
	if duration != nil {
		if seconds, ok := parseSeconds(*duration); ok {
			item.DurationMs = scrobbles.ValidDuration(milliseconds(&seconds))
		}
	}
	return item, nil
}

type correctedText struct {
	Corrected string `json:"corrected"`
	Text      string `json:"#text"`
}

type ignoredMessage struct {
	Code string `json:"code"`
	Text string `json:"#text"`
}

// scrobbleEntry is one `<scrobble>` or `<nowplaying>` element, echoing what the player sent.
type scrobbleEntry struct {
	Track          correctedText  `json:"track"`
	Artist         correctedText  `json:"artist"`
	Album          correctedText  `json:"album"`
	AlbumArtist    correctedText  `json:"albumArtist"`
	Timestamp      *string        `json:"timestamp,omitzero"`
	IgnoredMessage ignoredMessage `json:"ignoredMessage"`
}

// ignoredCodes are Last.fm's reasons for not taking a play. The others are "0".
var ignoredCodes = map[scrobbles.Outcome]string{
	scrobbles.OutcomeBadArtist: "1", scrobbles.OutcomeBadTrack: "2", scrobbles.OutcomeTooOld: "3", scrobbles.OutcomeTooNew: "4",
}

func newScrobbleEntry(item *catalog.Submission, outcome scrobbles.Outcome) scrobbleEntry {
	echo := func(raw *string) correctedText {
		out := correctedText{Corrected: "0"}
		if raw != nil {
			out.Text, _ = text.Clean(*raw)
		}
		return out
	}
	code := ignoredCodes[outcome]
	if code == "" {
		code = "0"
	}
	return scrobbleEntry{
		Track: echo(&item.Title), Artist: echo(&item.Artist), Album: echo(item.Album), AlbumArtist: echo(item.AlbumArtist),
		IgnoredMessage: ignoredMessage{Code: code},
	}
}

func (c *lastfmCall) updateNowPlaying() error {
	caller, err := c.session()
	if caller == nil {
		return err
	}
	item, err := c.submission("", 0)
	if err != nil {
		return err
	}
	if item == nil {
		return c.fail(lastfmMissingParameter, "artist and track are required")
	}
	outcome := scrobbles.OutcomeAccepted
	err = scrobbles.SetNowPlaying(c.Ctx, c.App, caller.UserID, *item)
	switch {
	case errors.Is(err, scrobbles.ErrBadArtist):
		outcome = scrobbles.OutcomeBadArtist
	case errors.Is(err, scrobbles.ErrBadTrack):
		outcome = scrobbles.OutcomeBadTrack
	case err != nil:
		return err
	}
	return c.ok(map[string]any{"nowplaying": newScrobbleEntry(item, outcome)})
}

func (c *lastfmCall) removeNowPlaying() error {
	caller, err := c.session()
	if caller == nil {
		return err
	}
	if err := scrobbles.ClearNowPlaying(c.Ctx, c.App, caller.UserID); err != nil {
		return err
	}
	return c.ok(nil)
}

func (c *lastfmCall) love(loved bool) error {
	caller, err := c.session()
	if caller == nil {
		return err
	}
	sentArtist, err := c.text("artist")
	if err != nil {
		return err
	}
	sentTitle, err := c.text("track")
	if err != nil {
		return err
	}
	artist, hasArtist := text.Clean(sentArtist)
	title, hasTitle := text.Clean(sentTitle)
	if !hasArtist || !hasTitle {
		return c.fail(lastfmMissingParameter, "artist and track are required")
	}
	conn, err := c.App.Acquire(c.Ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	q := db.New(conn)
	// The love belongs with the plays, which are stored under the corrected name.
	state, err := corrections.Load(c.Ctx, q, caller.UserID)
	if err != nil {
		return err
	}
	item, err := corrections.Apply(c.Ctx, q, caller.UserID, state, catalog.Submission{Artist: artist, Title: title})
	if err != nil {
		return err
	}
	// A track can be loved before anyone played it; one nobody knows cannot be loved already.
	var trackID *int64
	if loved {
		var id int64
		id, err = catalog.ResolveItem(c.Ctx, q, catalog.Tracks, item.Artist, item.Title)
		trackID = &id
	} else {
		trackID, err = catalog.FindByName(c.Ctx, q, catalog.Tracks, item.Artist, item.Title)
	}
	if err != nil {
		return err
	}
	if trackID != nil {
		if _, err := loves.Set(c.Ctx, conn, caller.UserID, catalog.Tracks, *trackID, loved, nil); err != nil {
			return err
		}
	}
	return c.ok(nil)
}

// batchSize is maxBatch when the body uses `name[i]` parameters and 1 when it does not. It is false
// when an index is not one we take.
func (c *lastfmCall) batchSize() (int, bool) {
	size := 1
	for _, field := range c.form {
		_, rest, ok := strings.Cut(field.Name, "[")
		if !ok {
			continue
		}
		digits, ok := strings.CutSuffix(rest, "]")
		if !ok {
			continue
		}
		index, ok := compat.ParseUint(digits, 32)
		if !ok {
			continue
		}
		if index >= maxBatch {
			return 0, false
		}
		size = maxBatch
	}
	return size, true
}

type scrobbleCounts struct {
	Accepted int `json:"accepted"`
	Ignored  int `json:"ignored"`
}

func (c *lastfmCall) scrobble() error {
	caller, err := c.session()
	if caller == nil {
		return err
	}
	size, ok := c.batchSize()
	if !ok {
		return c.fail(lastfmMissingParameter, "at most 50 scrobbles, numbered 0 to 49")
	}

	var items []catalog.Submission
	for index := range size {
		suffix := ""
		if size > 1 {
			suffix = "[" + strconv.Itoa(index) + "]"
		}
		timestamp, err := c.param("timestamp" + suffix)
		if err != nil {
			return err
		}
		if size > 1 && timestamp == nil {
			artist, err := c.param("artist" + suffix)
			if err != nil {
				return err
			}
			title, err := c.param("track" + suffix)
			if err != nil {
				return err
			}
			if artist == nil && title == nil {
				continue
			}
		}
		if timestamp == nil {
			timestamp = new("")
		}
		listenedAt, ok := parseSeconds(*timestamp)
		if !ok {
			return c.fail(lastfmMissingParameter, "timestamp is required")
		}
		item, err := c.submission(suffix, listenedAt)
		if err != nil {
			return err
		}
		if item == nil {
			return c.fail(lastfmMissingParameter, "artist and track are required")
		}
		items = append(items, *item)
	}
	if len(items) == 0 {
		return c.fail(lastfmMissingParameter, "no scrobbles")
	}

	outcomes, err := scrobbles.Submit(c.Ctx, c.App, caller.UserID, scrobbles.SourceLastfm, items)
	if err != nil {
		return err
	}
	entries := make([]scrobbleEntry, len(items))
	var counts scrobbleCounts
	for i, outcome := range outcomes {
		if outcome == scrobbles.OutcomeAccepted || outcome == scrobbles.OutcomeDuplicate {
			counts.Accepted++
		} else {
			counts.Ignored++
		}
		entries[i] = newScrobbleEntry(&items[i], outcome)
		entries[i].Timestamp = new(strconv.FormatInt(items[i].ListenedAt, 10))
	}

	answer := struct {
		Scrobble any            `json:"scrobble"`
		Accepted *int           `json:"accepted,omitzero"`
		Ignored  *int           `json:"ignored,omitzero"`
		Attr     scrobbleCounts `json:"@attr"`
	}{Scrobble: entries, Attr: counts}
	if c.asJSON {
		// Implementations read the counts from either place; one scrobble is an object, not an array.
		answer.Accepted, answer.Ignored = &counts.Accepted, &counts.Ignored
		if len(entries) == 1 {
			answer.Scrobble = entries[0]
		}
	}
	return c.ok(map[string]any{"scrobbles": answer})
}

// redirectToWebsite is where an app sends the user's browser: a desktop player with the token to
// approve, a web app with the address `cb` that gets a token once the user approves.
func redirectToWebsite(r *Request) error {
	web := r.App.Config.WebURL
	if web == "" {
		return r.Fail(CodeNotFound, "no website is configured")
	}
	query, err := r.Query()
	if err != nil {
		return err
	}
	location := web + "/connect/lastfm"
	if token := query.Ptr("token"); token != nil {
		// Only hex reaches the header.
		if _, ok := auth.ParseSecret(*token); !ok {
			return r.Fail(CodeInvalidRequest, "invalid token")
		}
		location = withParams(location, uriParam{"token", token})
	} else {
		callback := query.Ptr("cb")
		if callback == nil {
			return r.Fail(CodeInvalidRequest, "token or cb is required")
		}
		if !validCallback(*callback) {
			return r.Fail(CodeInvalidRequest, invalidCallback)
		}
		apiKey, _ := query.Get("api_key")
		if !validAPIKey(apiKey) {
			return r.Fail(CodeInvalidRequest, "invalid api_key")
		}
		location = withParams(location, uriParam{"cb", callback}, uriParam{"api_key", &apiKey})
	}
	r.Status(http.StatusFound)
	r.SetHeader("Location", location)
	return nil
}

const invalidCallback = "cb is an http or https address without a user name or fragment"

// validCallback judges the address of a web app. Nobody registers these, so the host the website
// shows is all a user can judge by. What makes an address look like another host is refused. Plain
// http stays: self-hosted apps live on home networks.
func validCallback(uri string) bool {
	if len(uri) > 500 {
		return false
	}
	for i := range len(uri) {
		if c := uri[i]; c <= ' ' || c >= 0x7f || c == '#' || c == '\\' {
			return false
		}
	}
	rest, ok := strings.CutPrefix(uri, "https://")
	if !ok {
		if rest, ok = strings.CutPrefix(uri, "http://"); !ok {
			return false
		}
	}
	host := rest
	if end := strings.IndexAny(rest, "/?"); end >= 0 {
		host = rest[:end]
	}
	return host != "" && host[0] != ':' && !strings.ContainsAny(host, "@%")
}

// authorizeLastfm is the signed-in user approving a web app: it answers where to send the browser
// next.
func authorizeLastfm(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	var body struct {
		Callback string `json:"callback"`
		APIKey   string `json:"api_key"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected callback and api_key")
	}
	if !validCallback(body.Callback) {
		return r.Fail(CodeInvalidRequest, invalidCallback)
	}
	if !validAPIKey(body.APIKey) {
		return r.Fail(CodeInvalidRequest, "invalid api_key")
	}
	secret := auth.NewSecret()
	if err := r.App.Queries().LastfmForgetRequests(r.Ctx); err != nil {
		return err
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
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	if works, err := auth.HoldToken(r.Ctx, q, *caller); err != nil {
		return err
	} else if !works {
		return r.SignedOut()
	}
	// Approved from the start. The app exchanges it as soon as the browser arrives, so it is short-lived.
	if err := q.LastfmAuthorize(r.Ctx, db.LastfmAuthorizeParams{TokenHash: auth.TokenHash(secret), ApiKey: body.APIKey, UserID: caller.UserID}); err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	return r.JSON(http.StatusOK, redirectTo{withParams(body.Callback, uriParam{"token", new(hex.EncodeToString(secret[:]))})})
}

func approveLastfm(r *Request) error {
	caller, err := r.Require(auth.AccessSession)
	if caller == nil {
		return err
	}
	var body struct {
		Token string `json:"token"`
	}
	if !r.Parse(&body) {
		return r.Fail(CodeInvalidRequest, "expected token")
	}
	secret, ok := auth.ParseSecret(body.Token)
	if !ok {
		return r.Fail(CodeNotFound, "no such token")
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
	defer tx.Rollback(r.Ctx)
	q := db.New(tx)
	if works, err := auth.HoldToken(r.Ctx, q, *caller); err != nil {
		return err
	} else if !works {
		return r.SignedOut()
	}
	updated, err := q.LastfmApprove(r.Ctx, db.LastfmApproveParams{UserID: caller.UserID, TokenHash: auth.TokenHash(secret)})
	if err != nil {
		return err
	}
	if err := tx.Commit(r.Ctx); err != nil {
		return err
	}
	if updated != 1 {
		return r.Fail(CodeNotFound, "no such token")
	}
	r.Status(http.StatusNoContent)
	return nil
}
