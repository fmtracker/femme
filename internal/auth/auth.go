// Package auth is about passwords, tokens and rate limits.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/fmtracker/femme/internal/app"
	"github.com/fmtracker/femme/internal/compat"
	"github.com/fmtracker/femme/internal/db"
)

// TokenKind is what a token was made for.
type TokenKind string

// The kinds. Player tokens are TokenAPI and TokenLastfm.
const (
	TokenSession TokenKind = "session"
	TokenAPI     TokenKind = "api"
	TokenLastfm  TokenKind = "lastfm"
	TokenApp     TokenKind = "app"
)

// Scopes are what a user let a third-party app do.
type Scopes struct{ Scrobble, ReadPrivate bool }

// ParseScopes reads the space-separated OAuth form. It fails when a name is unknown.
func ParseScopes(s string) (Scopes, bool) {
	var scopes Scopes
	for name := range strings.SplitSeq(s, " ") {
		switch name {
		case "":
		case "scrobble":
			scopes.Scrobble = true
		case "read:private":
			scopes.ReadPrivate = true
		default:
			return Scopes{}, false
		}
	}
	return scopes, true
}

func (s Scopes) String() string {
	switch {
	case s.Scrobble && s.ReadPrivate:
		return "scrobble read:private"
	case s.Scrobble:
		return "scrobble"
	case s.ReadPrivate:
		return "read:private"
	}
	return ""
}

// Access is what a route asks of its caller.
type Access int

const (
	// AccessScrobble is submitting plays, now playing, loves and covers.
	AccessScrobble Access = iota
	// AccessRead is public data computed for the caller, such as similarity.
	AccessRead
	// AccessPrivate is the caller's own private data.
	AccessPrivate
	// AccessIdentity is knowing who the caller is.
	AccessIdentity
	// AccessSession is account management, which only a signed-in session does.
	AccessSession
)

// Identity is the owner of the token a request carries.
type Identity struct {
	UserID   int64
	TokenID  int64
	Kind     TokenKind
	Username string
	Scopes   Scopes // only meaningful for app tokens
}

// Allows is the one rule every protocol uses for what a token may do.
func (i Identity) Allows(access Access) bool {
	switch i.Kind {
	case TokenSession:
		return true
	case TokenAPI, TokenLastfm: // player tokens scrobble and read
		return access == AccessScrobble || access == AccessRead || access == AccessIdentity
	}
	switch access {
	case AccessScrobble:
		return i.Scopes.Scrobble
	case AccessRead, AccessPrivate:
		return i.Scopes.ReadPrivate
	}
	return access == AccessIdentity
}

// Token is a new token. Text is the only copy of the secret.
type Token struct {
	ID        int64
	CreatedAt int64
	Text      string
}

// ValidUsername reports whether a username is 2 to 32 letters, digits, "_" or "-".
func ValidUsername(name string) bool {
	if len(name) < 2 || len(name) > 32 {
		return false
	}
	for i := range len(name) {
		if !compat.IsAlnum(name[i]) && name[i] != '_' && name[i] != '-' {
			return false
		}
	}
	return true
}

// ValidPassword reports whether a password is 8 to 128 bytes.
func ValidPassword(password string) bool { return len(password) >= 8 && len(password) <= 128 }

// What Login refuses.
var (
	ErrBadCredentials = errors.New("BadCredentials")
	ErrRateLimited    = errors.New("RateLimited")
)

// Login checks a username and password, counting failures per client address and per name and
// address. Suspended in the result is why the account may not be used, empty without a reason.
func Login(ctx context.Context, a *app.App, username, password, ip string) (db.AuthLoginRow, error) {
	valid := ValidUsername(username) && ValidPassword(password)
	// Invalid names share one bucket per address, so they cannot grow the table without bound.
	key := ""
	if valid {
		key = compat.Lower(username)
	}
	address, bucket := "loginip:"+ip, "login:"+key+":"+ip

	account, found, err := findLogin(ctx, a, key, valid, address, bucket)
	if err != nil {
		return db.AuthLoginRow{}, err
	}
	// No connection is held while waiting for a hash slot.
	hash := dummyHash
	if found {
		hash = account.PasswordHash
	}
	matches, err := passwordMatches(a, hash, password)
	if err != nil {
		return db.AuthLoginRow{}, err
	}
	if !found || !matches {
		return db.AuthLoginRow{}, ErrBadCredentials
	}
	return account, a.Queries().AuthForgive(ctx, db.AuthForgiveParams{Address: address, Name: bucket})
}

func findLogin(ctx context.Context, a *app.App, key string, valid bool, address, bucket string) (account db.AuthLoginRow, found bool, err error) {
	conn, err := a.Acquire(ctx)
	if err != nil {
		return account, false, err
	}
	defer conn.Release()
	q := db.New(conn)
	// Counted before the check so concurrent guesses cannot slip past the limit. The address comes
	// first: once it is refused it creates no more name buckets.
	count, err := Hit(ctx, q, address, 15*60)
	if err != nil {
		return account, false, err
	}
	if uint32(count) > a.Values().LoginFailures {
		return account, false, ErrRateLimited
	}
	if count, err = Hit(ctx, q, bucket, 15*60); err != nil {
		return account, false, err
	}
	if count > 10 {
		return account, false, ErrRateLimited
	}
	if !valid {
		return account, false, nil
	}
	account, err = q.AuthLogin(ctx, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return account, false, nil
	}
	return account, err == nil, err
}

// Hit adds one to the bucket, starting over once its window has passed, and returns the count.
func Hit(ctx context.Context, q *db.Queries, bucket string, seconds int32) (int32, error) {
	window, err := HitWindow(ctx, q, bucket, seconds)
	return window.Count, err
}

// HitWindow is Hit with the whole seconds until the bucket starts over.
func HitWindow(ctx context.Context, q *db.Queries, bucket string, seconds int32) (db.AuthHitWindowRow, error) {
	window, err := q.AuthHitWindow(ctx, db.AuthHitWindowParams{Bucket: bucket, Seconds: seconds})
	if err == nil && window.Count == 1 {
		// A new bucket is when the table grows, so that is when old ones go.
		err = q.AuthForgetWindows(ctx)
	}
	return window, err
}

// CreateToken stores a new token. Sessions expire after 30 days; other tokens last until revoked.
func CreateToken(ctx context.Context, q *db.Queries, userID int64, kind TokenKind, name *string) (Token, error) {
	secret := NewSecret()
	row, err := q.AuthCreateToken(ctx, db.AuthCreateTokenParams{UserID: userID, Kind: string(kind), Name: name, TokenHash: TokenHash(secret)})
	return Token{ID: row.ID, CreatedAt: row.CreatedAt, Text: hex.EncodeToString(secret[:])}, err
}

// CreateLoginToken stores a token for a login. It returns false when the password changed since it
// was verified or the account is suspended.
func CreateLoginToken(ctx context.Context, q *db.Queries, account db.AuthLoginRow, kind TokenKind) (Token, bool, error) {
	secret := NewSecret()
	// The share lock makes a concurrent password change either see this token or be seen here.
	row, err := q.AuthCreateLoginToken(ctx, db.AuthCreateLoginTokenParams{
		UserID: account.ID, Kind: string(kind), TokenHash: TokenHash(secret), PasswordHash: account.PasswordHash,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Token{}, false, nil
	}
	return Token{ID: row.ID, CreatedAt: row.CreatedAt, Text: hex.EncodeToString(secret[:])}, err == nil, err
}

// CreateAppToken stores a token a user granted to an app; it lasts until revoked.
func CreateAppToken(ctx context.Context, q *db.Queries, userID, appID int64, scope string) (string, error) {
	secret := NewSecret()
	err := q.AuthCreateAppToken(ctx, db.AuthCreateAppTokenParams{UserID: userID, TokenHash: TokenHash(secret), AppID: &appID, Scope: &scope})
	return hex.EncodeToString(secret[:]), err
}

// NewSecret returns 16 random bytes.
func NewSecret() [16]byte {
	var secret [16]byte
	_, _ = rand.Read(secret[:]) // never fails
	return secret
}

// NewKey returns a secret as text.
func NewKey() string {
	secret := NewSecret()
	return hex.EncodeToString(secret[:])
}

// ParseSecret returns the secret behind 32 hex characters.
func ParseSecret(s string) ([16]byte, bool) {
	var secret [16]byte
	if len(s) != 32 {
		return secret, false
	}
	_, err := hex.Decode(secret[:], []byte(s))
	return secret, err == nil
}

// TokenHash is what the database stores instead of a secret.
func TokenHash(secret [16]byte) []byte {
	sum := sha256.Sum256(secret[:])
	return sum[:]
}

// HoldToken reports whether the caller's token still works. Until the transaction ends no password
// change can get in between, so one either sees what is stored next or has ended the token here.
// First in its transaction.
func HoldToken(ctx context.Context, q *db.Queries, caller Identity) (bool, error) {
	if err := q.AuthHoldUser(ctx, caller.UserID); err != nil {
		return false, err
	}
	// On its own, to see what a change that held the row has committed.
	n, err := q.AuthTokenWorks(ctx, caller.TokenID)
	return n == 1, err
}

// Authenticate returns the identity behind a live token, or nil when it is malformed, unknown,
// expired or of a suspended account.
func Authenticate(ctx context.Context, q *db.Queries, token string) (*Identity, error) {
	secret, ok := ParseSecret(token)
	if !ok {
		return nil, nil
	}
	row, err := q.AuthAuthenticate(ctx, TokenHash(secret))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	kind := TokenKind(row.Kind)
	if !slices.Contains([]TokenKind{TokenSession, TokenAPI, TokenLastfm, TokenApp}, kind) {
		return nil, fmt.Errorf("unknown token kind %q", row.Kind)
	}
	identity := &Identity{UserID: row.UserID, TokenID: row.TokenID, Kind: kind, Username: row.Username}
	if row.Scope != nil {
		if identity.Scopes, ok = ParseScopes(*row.Scope); !ok {
			return nil, fmt.Errorf("unknown scope %q", *row.Scope)
		}
	}
	return identity, nil
}
