// Package connections has the accounts at other services: connecting them, and storing the plays of
// those that have any.
//
// A new service is a value of Service, its About, and a branch in parseAccount. One whose plays can be
// read also needs a branch in parsePlays and parseCovers.
//
// Users make their own app at the service and give us its public id. OAuth with PKCE needs no secret.
package connections

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/auth"
	"github.com/fmtracker/femme/internal/catalog"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
	"github.com/fmtracker/femme/internal/logx"
	"github.com/fmtracker/femme/internal/scrobbles"
	"github.com/fmtracker/femme/internal/text"
	"github.com/fmtracker/femme/internal/upstream"
)

// Service is one that accounts can be connected at.
type Service string

// Spotify is the only one so far.
const Spotify Service = "spotify"

// Services are all of them.
var Services = []Service{Spotify}

// About is what differs between services.
type About struct {
	AuthURL, APIURL string
	AuthorizePath   string
	TokenPath       string
	Scope           string
	AccountPath     string
	// PlaysPath is where plays are read, followed by the time in milliseconds to start after. Empty
	// for a service that is only shown.
	PlaysPath string
}

// AboutOf describes the service.
func AboutOf(a *app.App, service Service) About {
	switch service {
	case Spotify:
		return About{
			AuthURL:       a.Config.SpotifyAuthURL,
			APIURL:        a.Config.SpotifyAPIURL,
			AuthorizePath: "/authorize",
			TokenPath:     "/api/token",
			Scope:         "user-read-recently-played",
			AccountPath:   "/v1/me",
			PlaysPath:     "/v1/me/player/recently-played?limit=50&after=",
		}
	}
	panic("connections: unknown service " + string(service))
}

// ValidClientID reports whether this can be the id of an app, which ends up in addresses.
func ValidClientID(service Service, id string) bool {
	switch service {
	case Spotify:
		_, err := hex.DecodeString(id)
		return len(id) == 32 && err == nil
	}
	return false
}

func send(ctx context.Context, a *app.App, call upstream.Call) ([]byte, error) {
	call.NoRedirects, call.Timeout, call.MaxBody = true, 10*time.Second, 1024*1024
	answer, err := upstream.Do(ctx, a.HTTP, call)
	return answer.Body, err
}

func ask(ctx context.Context, a *app.App, service Service, path, access string, refusal *upstream.Refusal) ([]byte, error) {
	return send(ctx, a, upstream.Call{URL: AboutOf(a, service).APIURL + path, Authorization: "Bearer " + access, Refusal: refusal})
}

type tokens struct {
	AccessToken  string  `json:"access_token"`
	RefreshToken *string `json:"refresh_token"`
	ExpiresIn    *int32  `json:"expires_in"`
}

func askTokens(ctx context.Context, a *app.App, service Service, fields []compat.Pair, refusal *upstream.Refusal) (tokens, error) {
	about := AboutOf(a, service)
	body, err := send(ctx, a, upstream.Call{
		Method:      "POST",
		URL:         about.AuthURL + about.TokenPath,
		Body:        []byte(encode(fields)),
		ContentType: "application/x-www-form-urlencoded",
		Refusal:     refusal,
	})
	if err != nil {
		return tokens{}, err
	}
	var answer tokens
	return answer, parse(body, &answer)
}

func encode(fields []compat.Pair) string {
	var out strings.Builder
	for i, field := range fields {
		if i > 0 {
			out.WriteByte('&')
		}
		out.WriteString(field.Name + "=" + compat.Encode(field.Value))
	}
	return out.String()
}

// Available reports whether accounts can be connected here.
func Available(a *app.App) bool { return a.Config.WebURL != "" && a.Config.ConnectionsKey != nil }

// ReturnURL is the page of the website the service sends users back to. They have to enter it in their
// app there.
func ReturnURL(a *app.App, service Service) string {
	return a.Config.WebURL + "/settings/connections/" + string(service)
}

// Paused reports whether the service wants no more requests from this app for now. In the database, so
// that a restart, the server and the worker all know.
func Paused(ctx context.Context, a *app.App, service Service, clientID string) (bool, error) {
	found, err := a.Queries().ConnectionsPaused(ctx, db.ConnectionsPausedParams{Service: string(service), ClientID: clientID})
	return found == 1, err
}

func pause(ctx context.Context, a *app.App, service Service, clientID string, refusal upstream.Refusal) error {
	seconds := int32(60)
	if refusal.RetryAfter != nil {
		seconds = max(seconds, *refusal.RetryAfter)
	}
	q := a.Queries()
	if err := q.ConnectionsForgetPauses(ctx); err != nil {
		return err
	}
	if err := q.ConnectionsPause(ctx, db.ConnectionsPauseParams{Service: string(service), ClientID: clientID, Seconds: seconds}); err != nil {
		return err
	}
	logx.Warn("connections", "%s limits requests of an app, leaving it alone for %d s", service, seconds)
	return nil
}

const requestSeconds = 10 * 60

// Start returns where to send the user's browser.
func Start(ctx context.Context, a *app.App, userID int64, service Service, clientID string) (string, error) {
	secret := auth.NewSecret()
	random := make([]byte, 32)
	_, _ = rand.Read(random) // never fails
	verifier := hex.EncodeToString(random)
	digest := sha256.Sum256([]byte(verifier))

	conn, err := a.Acquire(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Release()
	q := db.New(conn)
	if err := q.ConnectionsForgetRequests(ctx); err != nil {
		return "", err
	}
	if err := q.ConnectionsStart(ctx, db.ConnectionsStartParams{
		StateHash: auth.TokenHash(secret), UserID: userID, Service: string(service), ClientID: clientID, Verifier: verifier, Seconds: requestSeconds,
	}); err != nil {
		return "", err
	}

	about := AboutOf(a, service)
	return about.AuthURL + about.AuthorizePath + "?" + encode([]compat.Pair{
		{Name: "response_type", Value: "code"},
		{Name: "client_id", Value: clientID},
		{Name: "code_challenge_method", Value: "S256"},
		{Name: "code_challenge", Value: base64.RawURLEncoding.EncodeToString(digest[:])},
		{Name: "scope", Value: about.Scope},
		{Name: "redirect_uri", Value: ReturnURL(a, service)},
		{Name: "state", Value: hex.EncodeToString(secret[:])},
		// The dialog lets someone who is signed in there with another account switch.
		{Name: "show_dialog", Value: "true"},
	}), nil
}

// Outcome is what became of connecting an account.
type Outcome string

// The outcomes.
const (
	Connected   Outcome = "connected"
	Stale       Outcome = "stale"
	NotAllowed  Outcome = "not_allowed"
	Unavailable Outcome = "unavailable"
)

// Finish is for a user who is back from the service with a code. The state proves that this same user
// left from here. Accounts must be Available.
func Finish(ctx context.Context, a *app.App, userID int64, service Service, state, code string) (Outcome, error) {
	secret, ok := auth.ParseSecret(state)
	if !ok {
		return Stale, nil
	}
	request, err := a.Queries().ConnectionsTakeRequest(ctx, db.ConnectionsTakeRequestParams{StateHash: auth.TokenHash(secret), UserID: userID, Service: string(service)})
	if errors.Is(err, pgx.ErrNoRows) {
		return Stale, nil
	}
	if err != nil {
		return "", err
	}

	// It may have begun while the user was away.
	if paused, err := Paused(ctx, a, service, request.ClientID); err != nil || paused {
		return Unavailable, err
	}

	var refusal upstream.Refusal
	granted, err := askTokens(ctx, a, service, []compat.Pair{
		{Name: "grant_type", Value: "authorization_code"},
		{Name: "client_id", Value: request.ClientID},
		{Name: "code_verifier", Value: request.Verifier},
		{Name: "code", Value: code},
		{Name: "redirect_uri", Value: ReturnURL(a, service)},
	}, &refusal)
	if err != nil {
		return failed(ctx, a, service, request.ClientID, "code", err, refusal)
	}
	about := AboutOf(a, service)
	body, err := ask(ctx, a, service, about.AccountPath, granted.AccessToken, &refusal)
	if err != nil && refusal.Status == 403 {
		// Spotify answers this to people the app may not serve, and when its owner has no Premium.
		logx.Warn("connections", "%s does not let someone connect: %s", service, refusal.Body[:min(len(refusal.Body), 200)])
		return NotAllowed, nil
	}
	if err != nil {
		return failed(ctx, a, service, request.ClientID, "account", err, refusal)
	}
	account, err := parseAccount(service, body)
	if err != nil {
		return failed(ctx, a, service, request.ClientID, "account", err, refusal)
	}
	if account.url != nil && !strings.HasPrefix(*account.url, "https://") {
		account.url = nil
	}
	reads := about.PlaysPath != ""
	var sealed []byte
	if reads {
		if sealed, err = seal(a.Config.ConnectionsKey, userID, stored{Access: granted.AccessToken, Refresh: granted.RefreshToken}); err != nil {
			return "", err
		}
	}
	// The same account again goes on where it stopped; another one starts now.
	return Connected, a.Queries().ConnectionsStore(ctx, db.ConnectionsStoreParams{
		UserID:      userID,
		Service:     string(service),
		AccountID:   account.id,
		AccountName: account.name,
		AccountUrl:  account.url,
		ClientID:    request.ClientID,
		Scrobbles:   reads,
		Tokens:      sealed,
		ExpiresIn:   granted.ExpiresIn,
		ReadThrough: time.Now().UnixMilli(),
	})
}

func failed(ctx context.Context, a *app.App, service Service, clientID, what string, err error, refusal upstream.Refusal) (Outcome, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if errors.Is(err, upstream.ErrBusy) {
		if err := pause(ctx, a, service, clientID, refusal); err != nil {
			return "", err
		}
	}
	logx.Warn("connections", "%s %s: %v %d", service, what, err, refusal.Status)
	return Unavailable, nil
}

// The worker's part.

const busyFor = 30 * time.Minute

// ReadNext reads the plays of the user who has waited longest. False when nobody is due.
func ReadNext(ctx context.Context, a *app.App) (bool, error) {
	if a.Config.ConnectionsKey == nil {
		return false, nil
	}
	worked := false
	for _, service := range Services {
		if AboutOf(a, service).PlaysPath == "" {
			continue
		}
		// Moved on first, so that one that keeps failing does not hold up the others, and so that nobody
		// else renews the same tokens: the service may accept each refresh token only once.
		due, err := a.Queries().ConnectionsDue(ctx, string(service))
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		worked = true
		var refusal upstream.Refusal
		err = read(ctx, a, service, due, &refusal)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			return false, ctx.Err()
		case errors.Is(err, upstream.ErrBusy):
			if err := pause(ctx, a, service, due.ClientID, refusal); err != nil {
				return false, err
			}
		case errors.Is(err, errSealed):
			// Another key than the one they were stored with. They stay, in case it comes back.
			logx.Warn("connections", "FEMME_CONNECTIONS_KEY does not open connection %d", due.ID)
		default:
			logx.Warn("connections", "%s plays of connection %d: %v %d", service, due.ID, err, refusal.Status)
		}
	}
	return worked, nil
}

func read(ctx context.Context, a *app.App, service Service, due db.ConnectionsDueRow, refusal *upstream.Refusal) error {
	path := AboutOf(a, service).PlaysPath + strconv.FormatInt(due.ReadThrough, 10)
	opened, err := unseal(a.Config.ConnectionsKey, due.UserID, due.Tokens)
	if err != nil {
		return err
	}
	has := &held{stored: opened, sealed: due.Tokens}
	if !due.Fresh {
		if has, err = refresh(ctx, a, service, due, has, refusal); has == nil {
			return err
		}
	}
	body, err := ask(ctx, a, service, path, has.Access, refusal)
	if err != nil {
		if refusal.Status == 403 || refusal.Status == 401 && !due.Fresh {
			return expire(ctx, a, service, due.ID, has)
		}
		if refusal.Status != 401 {
			return err
		}
		*refusal = upstream.Refusal{}
		if has, err = refresh(ctx, a, service, due, has, refusal); has == nil {
			return err
		}
		body, err = ask(ctx, a, service, path, has.Access, refusal)
		if err != nil && (refusal.Status == 401 || refusal.Status == 403) {
			return expire(ctx, a, service, due.ID, has)
		}
		if err != nil {
			return err
		}
	}
	items, ended, err := parsePlays(service, body, due.LastEnded)
	if err != nil {
		return err
	}
	if len(items) > 0 {
		if _, err := scrobbles.Submit(ctx, a, due.UserID, scrobbles.SourceConnection, items); err != nil {
			return err
		}
	}
	covers, err := parseCovers(service, body)
	if err != nil {
		return err
	}
	if err := storeCovers(ctx, a.Queries(), covers); err != nil {
		return err
	}
	through := due.ReadThrough
	if ended != nil {
		through = max(through, (*ended+1)*1000) // no two plays end within a second
	}
	values := a.Values()
	wait := values.ConnectionQuietSeconds
	if time.Now().UnixMilli()-through < busyFor.Milliseconds() {
		wait = values.ConnectionBusySeconds
	}
	return a.Queries().ConnectionsRead(ctx, db.ConnectionsReadParams{ID: due.ID, ReadThrough: through, LastEnded: ended, Wait: int32(wait)})
}

// storeCovers gives the images to the albums. One that is not there, as the user's corrections call it
// something else, goes without.
func storeCovers(ctx context.Context, q *db.Queries, covers []cover) error {
	for _, c := range covers {
		artist, hasArtist := text.Clean(c.artist)
		title, hasTitle := text.Clean(c.title)
		if !hasArtist || !hasTitle {
			continue
		}
		id, err := catalog.FindByName(ctx, q, catalog.Albums, artist, title)
		if err != nil {
			return err
		}
		if id == nil {
			continue
		}
		if err := q.ConnectionsSpotifyImages(ctx, db.ConnectionsSpotifyImagesParams{ID: *id, Images: c.images}); err != nil {
			return err
		}
	}
	return nil
}

// held are tokens, and what the row has when it still holds them.
type held struct {
	stored
	sealed []byte
}

// refresh returns new tokens, stored before they are used, or nil when the user has to connect again,
// or has changed the connection meanwhile.
func refresh(ctx context.Context, a *app.App, service Service, due db.ConnectionsDueRow, has *held, refusal *upstream.Refusal) (*held, error) {
	if has.Refresh == nil {
		return nil, expire(ctx, a, service, due.ID, has)
	}
	granted, err := askTokens(ctx, a, service, []compat.Pair{
		{Name: "grant_type", Value: "refresh_token"},
		{Name: "refresh_token", Value: *has.Refresh},
		{Name: "client_id", Value: due.ClientID},
	}, refusal)
	if err != nil {
		// The user took the permission back or deleted the app. After anything else the token may still be good.
		if bytes.Contains(refusal.Body, []byte("invalid_grant")) || bytes.Contains(refusal.Body, []byte("invalid_client")) {
			return nil, expire(ctx, a, service, due.ID, has)
		}
		return nil, err
	}
	renewed := stored{Access: granted.AccessToken, Refresh: granted.RefreshToken}
	if renewed.Refresh == nil {
		renewed.Refresh = has.Refresh
	}
	sealed, err := seal(a.Config.ConnectionsKey, due.UserID, renewed)
	if err != nil {
		return nil, err
	}
	kept, err := a.Queries().ConnectionsRenew(ctx, db.ConnectionsRenewParams{ID: due.ID, Old: has.sealed, New: sealed, ExpiresIn: granted.ExpiresIn})
	if err != nil || kept != 1 {
		return nil, err
	}
	return &held{stored: renewed, sealed: sealed}, nil
}

// expire is for when the service no longer lets us in. Not when the user has just connected again.
func expire(ctx context.Context, a *app.App, service Service, id int64, has *held) error {
	expired, err := a.Queries().ConnectionsExpire(ctx, db.ConnectionsExpireParams{ID: id, Tokens: has.sealed})
	if err == nil && expired == 1 {
		logx.Info("connections", "connection %d to %s has to be made again", id, service)
	}
	return err
}
