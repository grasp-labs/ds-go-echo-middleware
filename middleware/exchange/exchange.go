// Package exchange swaps the token a service was called with for one addressed
// to the platform service it calls next (RFC 8693), instead of passing the
// caller's token on. The new token keeps the caller as its subject and names
// this service in `act`. The service needs an `act` grant at the IdP for its
// own resource id, and a workload identity to authenticate with; see
// identity-server's Token-Exchange-Contract.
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
	accessTokenType = "urn:ietf:params:oauth:token-type:access_token"          //nolint:gosec // a URN, not a credential
	assertionType   = "urn:ietf:params:oauth:client-assertion-type:jwt-bearer" //nolint:gosec // a URN, not a credential
	tokenPath       = "/oauth/token/"
	maxBody         = 64 << 10

	// An issued token is reused until reuseMargin before it expires.
	reuseMargin = 30 * time.Second
	maxReusable = 10000

	// A shared exchange outlives any one caller giving up, but not this.
	flightTimeout = 10 * time.Second
)

// Assertion returns a JWT that proves which workload this service is, issued
// for audience by the platform it runs on (RFC 7523 §2.2): on AWS,
// awsidentity.Assertion. The service stores no secret.
type Assertion func(ctx context.Context, audience string) (string, error)

// Client exchanges tokens at the IdP for one service. It is safe for
// concurrent use; its zero value is not usable, use New.
type Client struct {
	issuer    string
	clientID  string
	assertion Assertion
	http      *http.Client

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

// New returns a Client for the IdP at issuer, authenticating as clientID with
// its workload's assertion. A nil httpClient uses one with a 5 s timeout.
// Redirects are never followed: a 307/308 would replay the caller's
// subject_token to another host.
func New(issuer, clientID string, assertion Assertion, httpClient *http.Client) (*Client, error) {
	issuer = strings.TrimRight(issuer, "/")
	if issuer == "" || clientID == "" || assertion == nil {
		return nil, errors.New("exchange: issuer, client id and assertion are required")
	}
	hc := http.Client{Timeout: 5 * time.Second}
	if httpClient != nil {
		hc = *httpClient
	}
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{issuer: issuer, clientID: clientID, assertion: assertion, http: &hc}, nil
}

// RefusedError is the IdP refusing the caller's token: the caller, not the
// platform, is at fault, so it is not retried.
type RefusedError struct{ Description string }

func (e *RefusedError) Error() string { return "exchange: refused: " + e.Description }

// TokenRejected marks the caller's token as the cause, for consumers that
// cannot import this package.
func (e *RefusedError) TokenRejected() bool { return true }

// Authorization turns an inbound Authorization header, Bearer or DPoP, into
// one for resource. What it returns is a bearer token: it stays on the platform.
func (c *Client) Authorization(ctx context.Context, authorization, resource string) (string, error) {
	return authorizationWith(ctx, authorization, resource, c.Token)
}

// LongAuthorization is Authorization with a long token: see LongToken.
func (c *Client) LongAuthorization(ctx context.Context, authorization, resource string) (string, error) {
	return authorizationWith(ctx, authorization, resource, c.LongToken)
}

func authorizationWith(ctx context.Context, authorization, resource string, token func(context.Context, string, string) (string, error)) (string, error) {
	scheme, inbound, _ := strings.Cut(authorization, " ")
	if !strings.EqualFold(scheme, "Bearer") && !strings.EqualFold(scheme, "DPoP") {
		return "", &RefusedError{Description: "no token"}
	}
	t, err := token(ctx, strings.TrimSpace(inbound), resource)
	if err != nil {
		return "", err
	}
	return "Bearer " + t, nil
}

// Token returns a token for resource acting for the subject of bearer: a
// user, an app or an agent. A token is reused, per bearer and resource, until
// shortly before it expires, and concurrent callers for the same pair share
// one exchange.
func (c *Client) Token(ctx context.Context, bearer, resource string) (string, error) {
	if bearer == "" {
		return "", &RefusedError{Description: "no token"}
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

// LongToken is Token for the call that queues work: the callee keeps the
// token until the work runs. A long token is good for up to 15 minutes, past
// the caller's own but never past the login or the run it began with. The
// service's grant must issue long tokens. It is exchanged on every call: a
// reused one would have less time left than the work needs.
func (c *Client) LongToken(ctx context.Context, bearer, resource string) (string, error) {
	if bearer == "" {
		return "", &RefusedError{Description: "no token"}
	}
	token, _, err := c.exchange(ctx, bearer, resource, true)
	return token, err
}

func (c *Client) fly(ctx context.Context, key, bearer, resource string, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, flightTimeout)
	defer cancel()
	token, expiresIn, err := c.exchange(ctx, bearer, resource, false)

	c.mu.Lock()
	delete(c.flights, key)
	if err == nil {
		c.remember(key, token, expiresIn)
	}
	c.mu.Unlock()

	f.token, f.err = token, err
	close(f.done)
}

func (c *Client) exchange(ctx context.Context, bearer, resource string, long bool) (string, time.Duration, error) {
	assertion, err := c.assertion(ctx, c.issuer)
	if err != nil {
		return "", 0, fmt.Errorf("exchange: workload assertion: %w", err)
	}
	form := url.Values{
		"grant_type":            {grantType},
		"subject_token":         {bearer},
		"subject_token_type":    {accessTokenType},
		"resource":              {resource},
		"client_id":             {c.clientID},
		"client_assertion_type": {assertionType},
		"client_assertion":      {assertion},
	}
	if long {
		form.Set("lifetime", "long")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.issuer+tokenPath, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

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
