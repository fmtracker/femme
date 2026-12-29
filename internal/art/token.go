package art

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/fmtracker/femme/internal/upstream"
)

const tokenRetry = 30 * time.Second

// appToken signs in as an app, with the client credentials of OAuth.
type appToken struct {
	client       *client
	TokenURL     string
	ClientID     string
	ClientSecret string

	mu      sync.Mutex
	token   string
	expires time.Time
	// After a failed token fetch, retryAt holds off the next one and
	// tokenErr is returned meanwhile, so bad credentials can't flood
	// the token endpoint.
	retryAt  time.Time
	tokenErr error
}

func newAppToken(c *client, url, id, secret string) *appToken {
	return &appToken{client: c, TokenURL: url, ClientID: strings.TrimSpace(id), ClientSecret: strings.TrimSpace(secret)}
}

func (a *appToken) configured() bool { return a.ClientID != "" && a.ClientSecret != "" }

// resetToken drops tok unless another request already replaced it, and holds
// off the next fetch so a token that is rejected on sight can't loop.
func (a *appToken) resetToken(tok string, err error) {
	a.mu.Lock()
	if a.token == tok {
		a.token = ""
		a.retryAt, a.tokenErr = time.Now().Add(tokenRetry), err
	}
	a.mu.Unlock()
}

// accessToken returns a cached client-credentials token, refreshing it when
// expired. The lock is held during refresh so concurrent callers share one.
func (a *appToken) accessToken(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if a.token != "" && now.Before(a.expires) {
		return a.token, nil
	}
	if now.Before(a.retryAt) {
		return "", a.tokenErr
	}
	tok, err := a.fetchToken(ctx)
	if err != nil {
		// Don't hold off on our own cancellation; that says nothing about the source.
		if ctx.Err() == nil {
			a.retryAt, a.tokenErr = now.Add(tokenRetry), err
		}
		return "", err
	}
	return tok, nil
}

// fetchToken requests a new token; the caller holds a.mu.
func (a *appToken) fetchToken(ctx context.Context) (string, error) {
	answer, err := a.client.do(ctx, upstream.Call{
		Method:        "POST",
		URL:           a.TokenURL,
		Body:          []byte("grant_type=client_credentials"),
		ContentType:   "application/x-www-form-urlencoded",
		Authorization: "Basic " + base64.StdEncoding.EncodeToString([]byte(a.ClientID+":"+a.ClientSecret)),
	})
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(answer.Body, &out); err != nil {
		return "", err
	}
	if out.AccessToken == "" {
		return "", errNoAccess
	}
	ttl := max(out.ExpiresIn-30, 30)
	a.token = out.AccessToken
	a.expires = time.Now().Add(time.Duration(ttl) * time.Second)
	return a.token, nil
}
