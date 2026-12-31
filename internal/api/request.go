package api

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/logx"
)

const jsonType = "application/json; charset=UTF-8"

// Request is one request and the answer to it, which is sent when the handler returns.
type Request struct {
	*Server
	// Ctx does not end when the client leaves, except for a read: what it sent is stored all the same.
	Ctx context.Context
	gin *gin.Context

	status int
	body   []byte
	sent   bool // whether the handler wrote the answer itself

	bearer     *auth.Identity
	identified bool
	query      compat.Values
	queryErr   error
	queryRead  bool
	// isRead is whether the answer is data to be read, and not a token or the result of a change.
	isRead bool
}

type handler func(*Request) error

// handle runs a handler under the rules all routes share.
func (s *Server) handle(h handler) gin.HandlerFunc {
	return func(c *gin.Context) {
		r := s.newRequest(c)
		err := r.dispatch(h)
		if err != nil && !r.sent {
			r.fail500(err)
		}
		if !r.sent {
			r.send()
		}
	}
}

func (s *Server) newRequest(c *gin.Context) *Request {
	return &Request{Server: s, Ctx: context.WithoutCancel(c.Request.Context()), gin: c, status: http.StatusOK}
}

func (r *Request) dispatch(h handler) error {
	r.App.Settings.Refresh(r.Ctx)
	// A browser hides every other header from a page on another origin.
	if r.App.Config.CORSOrigin != "" {
		r.SetHeader("Access-Control-Expose-Headers", "ETag, Retry-After, X-RateLimit-Limit, X-RateLimit-Remaining, X-RateLimit-Reset-In")
	}
	// Art is exempt: one page shows many images, and upstream fetches have their own cap per address.
	path := r.Path()
	if r.Method() == http.MethodGet && strings.HasPrefix(path, "/v1/") && !strings.HasPrefix(path, "/v1/art/") {
		r.isRead = true
		if admitted, err := r.admitRead(); err != nil || !admitted {
			return err
		}
		// A read stores nothing, so its queries end when the client leaves.
		r.Ctx = r.gin.Request.Context()
	}
	if err := h(r); err != nil {
		if r.Ctx.Err() != nil {
			panic(http.ErrAbortHandler) // there is nobody to answer
		}
		return err
	}
	if r.isRead && r.Method() == http.MethodGet {
		r.answerUnchanged()
	}
	return nil
}

// Method is the request method.
func (r *Request) Method() string { return r.gin.Request.Method }

// Path is the path as the client wrote it, without decoding.
func (r *Request) Path() string { return rawPath(r.gin.Request) }

// RawQuery is the query string as the client wrote it.
func (r *Request) RawQuery() string { return r.gin.Request.URL.RawQuery }

// Param is a path segment, without decoding.
func (r *Request) Param(name string) string { return strings.TrimSuffix(r.gin.Param(name), noSegment) }

// ID is a path segment as an id.
func (r *Request) ID(name string) (int64, bool) { return compat.ParseInt(r.Param(name), 64) }

// Header is the first header line of that name, or nil.
func (r *Request) Header(name string) *string {
	lines := r.gin.Request.Header[http.CanonicalHeaderKey(name)]
	if len(lines) == 0 {
		return nil
	}
	return &lines[0]
}

// Query is the query string. The error is compat.ErrEscape, which a handler returns as it is.
func (r *Request) Query() (compat.Values, error) {
	if !r.queryRead {
		r.queryRead = true
		r.query, r.queryErr = compat.ParseValues(r.RawQuery(), compat.MaxQuery)
	}
	return r.query, r.queryErr
}

// Form is the body as a form, whatever type it says it has.
func (r *Request) Form() (compat.Values, error) {
	return compat.ParseValues(string(r.Body()), compat.MaxForm)
}

// Body is the whole body, at most 2 MB.
func (r *Request) Body() []byte {
	body, _ := r.gin.Get(bodyKey)
	data, _ := body.([]byte)
	return data
}

// Parse reads a JSON body into the struct v points to, under the rules of compat.Unmarshal.
func (r *Request) Parse(v any) bool { return compat.Unmarshal(r.Body(), v) == nil }

// SetHeader adds a header to the answer, with its name exactly as given.
func (r *Request) SetHeader(name, value string) {
	r.gin.Writer.Header()[name] = []string{value}
}

// HasHeader reports whether the answer has that header, by the exact name.
func (r *Request) HasHeader(name string) bool { return r.gin.Writer.Header()[name] != nil }

// Status sets the status of an answer without a body.
func (r *Request) Status(status int) { r.status = status }

// JSON answers with v.
func (r *Request) JSON(status int, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	r.Bytes(status, jsonType, body)
	return nil
}

// Bytes answers with a body of any type.
func (r *Request) Bytes(status int, contentType string, body []byte) {
	r.status, r.body = status, body
	r.SetHeader("Content-Type", contentType)
}

// Code is the reason of an error in /v1.
type Code string

// The codes. Each has one status.
const (
	CodeInvalidRequest Code = "invalid_request"
	CodeUnauthorized   Code = "unauthorized"
	CodeForbidden      Code = "forbidden"
	CodeNotFound       Code = "not_found"
	CodeUsernameTaken  Code = "username_taken"
	CodeConflict       Code = "conflict"
	CodeTooLarge       Code = "too_large"
	CodeRateLimited    Code = "rate_limited"
	CodeUnavailable    Code = "unavailable"
	CodeInternal       Code = "internal"
)

var statuses = map[Code]int{
	CodeInvalidRequest: http.StatusBadRequest, CodeUnauthorized: http.StatusUnauthorized, CodeForbidden: http.StatusForbidden,
	CodeNotFound: http.StatusNotFound, CodeUsernameTaken: http.StatusConflict, CodeConflict: http.StatusConflict,
	CodeTooLarge: http.StatusRequestEntityTooLarge, CodeRateLimited: http.StatusTooManyRequests,
	CodeUnavailable: http.StatusServiceUnavailable, CodeInternal: http.StatusInternalServerError,
}

type failure struct {
	Error struct {
		Code    Code   `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Fail answers with an error in the shape of /v1.
func (r *Request) Fail(code Code, format string, args ...any) error {
	var f failure
	f.Error.Code = code
	f.Error.Message = format
	if len(args) > 0 {
		f.Error.Message = fmt.Sprintf(format, args...)
	}
	return r.JSON(statuses[code], f)
}

// TurnedOff is the answer to something new while its switch is off.
func (r *Request) TurnedOff(what string) error {
	return r.Fail(CodeForbidden, "%s are turned off here", what)
}

// SignedOut is the answer when the caller's token stopped working during the request. The caller
// rolls its transaction back.
func (r *Request) SignedOut() error { return r.Fail(CodeUnauthorized, "missing or invalid token") }

// Identify returns who the `Authorization: <scheme> <token>` header names, or nil.
func (r *Request) Identify(scheme string) (*auth.Identity, error) {
	isBearer := scheme == "Bearer"
	if isBearer && r.identified {
		return r.bearer, nil
	}
	var found *auth.Identity
	header := r.Header("Authorization")
	if header != nil && len(*header) > len(scheme) && compat.Lower((*header)[:len(scheme)]) == compat.Lower(scheme) && (*header)[len(scheme)] == ' ' {
		var err error
		if found, err = auth.Authenticate(r.Ctx, r.App.Lookups(), (*header)[len(scheme)+1:]); err != nil {
			return nil, err
		}
	}
	if isBearer {
		r.bearer, r.identified = found, true
	}
	return found, nil
}

// Require returns the caller in /v1. When the request may not proceed it answers 401 or 403 itself
// and returns nil.
func (r *Request) Require(access auth.Access) (*auth.Identity, error) {
	caller, err := r.Identify("Bearer")
	if err != nil {
		return nil, err
	}
	if caller == nil {
		return nil, r.Fail(CodeUnauthorized, "missing or invalid token")
	}
	if !caller.Allows(access) {
		return nil, r.Fail(CodeForbidden, "this token may not do that")
	}
	return caller, nil
}

// admitRead lets signed-in callers read freely and counts everyone else. It answers the request
// itself when it refuses.
func (r *Request) admitRead() (bool, error) {
	if caller, err := r.Identify("Bearer"); err != nil || caller != nil {
		return err == nil, err
	}
	key := r.Header("X-Api-Key")
	if key == nil {
		query, err := r.Query()
		if err != nil {
			return false, err
		}
		key = query.Ptr("api_key")
	}
	allowed, known, err := r.CountRead(key)
	switch {
	case err != nil:
		return false, err
	case !allowed:
		return false, r.Fail(CodeRateLimited, "too many requests, try again later")
	case key != nil && !known:
		return false, r.Fail(CodeUnauthorized, "unknown api key")
	}
	return true, nil
}

// CountRead counts one read against the client's address, with a higher limit when a known API key
// is sent. Keys are public and free to make, so more of them from one address buy nothing. The
// answer says how much is left.
func (r *Request) CountRead(key *string) (allowed, known bool, err error) {
	values := r.App.Values()
	q := r.App.Lookups()
	if key != nil {
		// Parsing first keeps bytes the database would reject out of the query.
		if _, ok := auth.ParseSecret(*key); ok {
			if known, err = appExists(r.Ctx, q, *key); err != nil {
				return false, false, err
			}
		}
	}
	limit, bucket := values.AnonRate, "read:"+r.ClientIP()
	if known {
		limit, bucket = values.KeyRate, "key:"+r.ClientIP()
	}
	if limit == 0 {
		return true, known, nil
	}
	// Unknown keys are counted too, or guessing them would be free.
	window, err := auth.HitWindow(r.Ctx, q, bucket, 60)
	if err != nil {
		return false, known, err
	}
	count := uint32(window.Count) // starts at 1 and only grows
	reset := strconv.Itoa(int(window.ResetIn))
	r.SetHeader("X-RateLimit-Limit", strconv.FormatUint(uint64(limit), 10))
	r.SetHeader("X-RateLimit-Remaining", strconv.FormatUint(uint64(limit-min(limit, count)), 10))
	r.SetHeader("X-RateLimit-Reset-In", reset)
	if count > limit {
		r.SetHeader("Retry-After", reset)
	}
	return count <= limit, known, nil
}

// The most header lines of a request that are looked at.
const maxHeaders = 32

// ClientIP is the address limits count this client by.
func (r *Request) ClientIP() string {
	request := r.gin.Request
	lines := 0
	for _, values := range request.Header {
		lines += len(values)
	}
	if request.Host != "" {
		lines++
	}
	// A proxy may append its own header line, so the last one counts. With too many, that line may
	// have been among those left out, so none of them is trusted.
	var forwarded *string
	if all := request.Header["X-Forwarded-For"]; lines < maxHeaders && len(all) > 0 {
		forwarded = &all[len(all)-1]
	}
	address, _ := netip.ParseAddrPort(request.RemoteAddr)
	return auth.ClientIP(r.App.Config.TrustProxy, address.Addr(), forwarded)
}

// answerUnchanged names the body with a hash, and leaves it out when the client already has that one.
func (r *Request) answerUnchanged() {
	// A stream or an export has already been sent.
	if r.sent || r.status != http.StatusOK {
		return
	}
	// Weak, because a proxy may compress the body.
	tag := fmt.Sprintf(`W/"%016x"`, compat.Hash(0, r.body))
	r.SetHeader("ETag", tag)
	// The answer can depend on the caller, and it is only good after asking again.
	r.SetHeader("Cache-Control", "private, no-cache")
	known := r.Header("If-None-Match")
	if known == nil || !matchesTag(*known, tag) {
		return
	}
	r.status, r.body = http.StatusNotModified, nil
	delete(r.gin.Writer.Header(), "Content-Type")
}

func matchesTag(list, tag string) bool {
	for part := range strings.SplitSeq(list, ",") {
		known := strings.Trim(part, " \t")
		if known == "*" || strings.TrimPrefix(known, "W/") == tag[2:] {
			return true
		}
	}
	return false
}

// fail500 answers an error no handler expected, in the shape of the protocol the path belongs to.
func (r *Request) fail500(err error) {
	bad := errors.Is(err, compat.ErrEscape)
	path := r.Path()
	if !bad {
		// Only the path: query strings and bodies can carry credentials.
		logx.Warn("app", "%s %s: %v", r.Method(), path, err)
	}
	message, code, status := "internal error", CodeInternal, http.StatusInternalServerError
	if bad {
		message, code, status = "malformed percent escape", CodeInvalidRequest, http.StatusBadRequest
	}
	switch {
	case strings.HasPrefix(path, "/oauth/"):
		err = r.failOAuth(bad)
	case strings.HasPrefix(path, "/2.0"):
		err = r.failLastfm(bad)
	case strings.HasPrefix(path, "/1/"), path == webScrobblerPath:
		err = r.failListenBrainz(status, message)
	default:
		err = r.Fail(code, "%s", message)
	}
	if err != nil {
		r.status, r.body = http.StatusInternalServerError, nil
	}
}

// send writes the answer. A client that reads nothing for 10 seconds loses its connection.
func (r *Request) send() {
	w := r.gin.Writer
	header := w.Header()
	header["Date"] = nil // the server adds none
	if header["Content-Type"] == nil {
		header["Content-Type"] = nil // nor guesses the type
	}
	if r.status != http.StatusNoContent && r.status != http.StatusNotModified {
		header["Content-Length"] = []string{strconv.Itoa(len(r.body))}
	}
	w.WriteHeader(r.status)
	w.WriteHeaderNow()
	r.write(r.body, 10*time.Second)
}

// write sends part of an answer. Each 64 KB may take as long as patience.
func (r *Request) write(data []byte, patience time.Duration) bool {
	control := http.NewResponseController(r.gin.Writer)
	for len(data) > 0 {
		part := data[:min(len(data), 64*1024)]
		_ = control.SetWriteDeadline(time.Now().Add(patience))
		if _, err := r.gin.Writer.Write(part); err != nil {
			return false
		}
		data = data[len(part):]
	}
	return true
}

// maxUnix bounds query times well inside what a timestamp column can hold.
const maxUnix = 100_000_000_000

// timeParam reads an optional Unix time in seconds.
func timeParam(value *string) (*int64, bool) {
	if value == nil {
		return nil, true
	}
	n, ok := intParam(value, 0, -maxUnix, maxUnix)
	return &n, ok
}

// intParam reads an integer query parameter from least to most, or fallback when it is absent.
func intParam(value *string, fallback, least, most int64) (int64, bool) {
	if value == nil {
		return fallback, true
	}
	n, ok := compat.ParseInt(*value, 64)
	return n, ok && n >= least && n <= most
}
