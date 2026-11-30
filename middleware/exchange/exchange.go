// Package exchange swaps the token a service was called with for one addressed
// to the platform service it calls next (RFC 8693), instead of passing the
// caller's token on. The new token keeps the caller as its subject and names
// this service in `act`. The service needs an `act` grant at the IdP for its
// own resource id; see identity-server's Token-Exchange-Contract.
package exchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	grantType       = "urn:ietf:params:oauth:grant-type:token-exchange"
	accessTokenType = "urn:ietf:params:oauth:token-type:access_token" //nolint:gosec // a URN, not a credential
	tokenPath       = "/oauth/token/"
	maxBody         = 64 << 10

	// An issued token is reused until reuseMargin before it expires.
	reuseMargin = 30 * time.Second
	maxReusable = 10000

	// A shared exchange outlives any one caller giving up, but not this.
	flightTimeout = 10 * time.Second
)

// Client exchanges tokens at the IdP for one service. It is safe for
// concurrent use; its zero value is not usable, use New.
type Client struct {
	tokenURL     string
	clientID     string
	clientSecret string
	http         *http.Client

	mu       sync.Mutex
	reusable map[string]issued
	flights  map[string]*flight
}

type issued struct {
	token string
	until time.Time
}

// flight is one exchange in progress; callers for the same key wait on it.
type flight struct {
	done  chan struct{}
	token string
	err   error
}

// New returns a Client for the IdP at issuer, authenticating as clientID.
// A nil httpClient uses one with a 5 s timeout. Redirects are never followed:
// a 307/308 would replay the caller's subject_token to another host.
func New(issuer, clientID, clientSecret string, httpClient *http.Client) *Client {
	hc := http.Client{Timeout: 5 * time.Second}
	if httpClient != nil {
		hc = *httpClient
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{
		tokenURL:     strings.TrimRight(issuer, "/") + tokenPath,
		clientID:     clientID,
		clientSecret: clientSecret,
		http:         &hc,
	}
}

// RefusedError is the IdP refusing the caller's token: the caller, not the
// platform, is at fault, so it is not retried.
type RefusedError struct{ Description string }

func (e *RefusedError) Error() string { return "exchange: refused: " + e.Description }

// TokenRejected marks the caller's token as the cause, for consumers that
// cannot import this package.
func (e *RefusedError) TokenRejected() bool { return true }

// Authorization turns an inbound Authorization header into one for resource.
func (c *Client) Authorization(ctx context.Context, authorization, resource string) (string, error) {
	const p = "Bearer "
	if len(authorization) < len(p) || !strings.EqualFold(authorization[:len(p)], p) {
		return "", &RefusedError{Description: "no bearer token"}
	}
	token, err := c.Token(ctx, strings.TrimSpace(authorization[len(p):]), resource)
	if err != nil {
		return "", err
	}
	return "Bearer " + token, nil
}

// Token returns a token for resource acting for the subject of bearer. A token
// is reused, per bearer and resource, until shortly before it expires, and
// concurrent callers for the same pair share one exchange.
func (c *Client) Token(ctx context.Context, bearer, resource string) (string, error) {
	if bearer == "" {
		return "", &RefusedError{Description: "no bearer token"}
	}
	key := reuseKey(bearer, resource)

	c.mu.Lock()
	if e, ok := c.reusable[key]; ok && time.Now().Before(e.until) {
		c.mu.Unlock()
		return e.token, nil
	}
	f, ok := c.flights[key]
	if !ok {
		f = &flight{done: make(chan struct{})}
		if c.flights == nil {
			c.flights = make(map[string]*flight)
		}
		c.flights[key] = f
		go c.fly(context.WithoutCancel(ctx), key, bearer, resource, f)
	}
	c.mu.Unlock()

	select {
	case <-f.done:
		return f.token, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (c *Client) fly(ctx context.Context, key, bearer, resource string, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, flightTimeout)
	defer cancel()
	token, expiresIn, err := c.exchange(ctx, bearer, resource)

	c.mu.Lock()
	delete(c.flights, key)
	if err == nil {
		c.remember(key, token, expiresIn)
	}
	c.mu.Unlock()

	f.token, f.err = token, err
	close(f.done)
}

func (c *Client) exchange(ctx context.Context, bearer, resource string) (string, time.Duration, error) {
	form := url.Values{
		"grant_type":         {grantType},
		"subject_token":      {bearer},
		"subject_token_type": {accessTokenType},
		"resource":           {resource},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// RFC 6749 §2.3.1: form-encode each part, then Basic.
	req.SetBasicAuth(url.QueryEscape(c.clientID), url.QueryEscape(c.clientSecret))

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("exchange: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck

	var body struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return "", 0, fmt.Errorf("exchange: reading response: %w", err)
	}
	_ = json.Unmarshal(raw, &body)

	switch {
	case resp.StatusCode == http.StatusOK && body.AccessToken != "" && strings.EqualFold(body.TokenType, "bearer"):
		return body.AccessToken, time.Duration(body.ExpiresIn) * time.Second, nil
	case resp.StatusCode == http.StatusBadRequest && body.Error == "invalid_request":
		return "", 0, &RefusedError{Description: body.Description}
	default:
		// invalid_client, unauthorized_client and invalid_target are this
		// service's configuration; 429 is its grant's budget; 5xx is an outage.
		return "", 0, fmt.Errorf("exchange: %s: %s %s", resp.Status, body.Error, body.Description)
	}
}

// reuseKey names one token for one resource. The bearer is hashed, never kept.
func reuseKey(bearer, resource string) string {
	sum := sha256.Sum256([]byte(bearer))
	return resource + "|" + hex.EncodeToString(sum[:])
}

// remember keeps a token that says when it expires; one that does not is
// exchanged again on each call. c.mu is held.
func (c *Client) remember(key, token string, expiresIn time.Duration) {
	ttl := expiresIn - reuseMargin
	if ttl <= 0 {
		return
	}
	now := time.Now()
	if c.reusable == nil {
		c.reusable = make(map[string]issued)
	}
	if len(c.reusable) >= maxReusable {
		for k, e := range c.reusable {
			if !now.Before(e.until) {
				delete(c.reusable, k)
			}
		}
		if len(c.reusable) >= maxReusable {
			clear(c.reusable)
		}
	}
	c.reusable[key] = issued{token: token, until: now.Add(ttl)}
}

// IsRefused reports whether err is the IdP refusing the caller's token.
func IsRefused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}
