package exchange_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/exchange"
)

const resource = "https://grasp-daas.com/api/iam/v1"

// idp answers token exchanges; status and body are what it replies.
func idp(t *testing.T, status int, body func(n int64) string) (*exchange.Client, *atomic.Int64) {
	t.Helper()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		require.Equal(t, "/oauth/token/", r.URL.Path)
		require.NoError(t, r.ParseForm())
		assert.Empty(t, r.Header.Get("Authorization"), "no client secret")
		assert.Equal(t, "tools", r.PostForm.Get("client_id"))
		assert.Equal(t, "urn:ietf:params:oauth:client-assertion-type:jwt-bearer", r.PostForm.Get("client_assertion_type"))
		assert.Equal(t, "workload for "+"http://"+r.Host, r.PostForm.Get("client_assertion"))
		assert.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", r.PostForm.Get("grant_type"))
		assert.Equal(t, "urn:ietf:params:oauth:token-type:access_token", r.PostForm.Get("subject_token_type"))
		assert.Equal(t, resource, r.PostForm.Get("resource"))
		assert.NotEmpty(t, r.PostForm.Get("subject_token"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body(n))
	}))
	t.Cleanup(srv.Close)
	return client(t, srv.URL+"/", nil), &calls
}

// workload is the platform's assertion: issued for the IdP it is sent to.
func workload(_ context.Context, audience string) (string, error) {
	return "workload for " + audience, nil
}

func client(t *testing.T, issuer string, hc *http.Client) *exchange.Client {
	t.Helper()
	c, err := exchange.New(issuer, "tools", workload, hc)
	require.NoError(t, err)
	return c
}

func TestNew_NeedsIssuerClientAndAssertion(t *testing.T) {
	for _, tc := range []struct {
		issuer, clientID string
		assertion        exchange.Assertion
	}{
		{"", "tools", workload},
		{"https://idp.invalid", "", workload},
		{"https://idp.invalid", "tools", nil},
	} {
		_, err := exchange.New(tc.issuer, tc.clientID, tc.assertion, nil)
		assert.Error(t, err)
	}
}

func TestToken_WorkloadWithoutAnAssertionIsNotTheCallersFault(t *testing.T) {
	c, err := exchange.New("https://idp.invalid", "tools", func(context.Context, string) (string, error) {
		return "", errors.New("no role")
	}, nil)
	require.NoError(t, err)
	_, err = c.Token(context.Background(), "caller", resource)
	require.ErrorContains(t, err, "no role")
	assert.False(t, exchange.IsRefused(err))
}

func issued(expiresIn int) func(int64) string {
	return func(n int64) string {
		return fmt.Sprintf(`{"access_token":"inner-%d","token_type":"Bearer","expires_in":%d}`, n, expiresIn)
	}
}

func TestAuthorization_ExchangesTheCallersToken(t *testing.T) {
	c, calls := idp(t, http.StatusOK, issued(300))
	for _, inbound := range []string{"Bearer caller", "DPoP caller"} {
		got, err := c.Authorization(context.Background(), inbound, resource)
		require.NoError(t, err)
		assert.Equal(t, "Bearer inner-1", got, "a bearer token, whatever came in")
	}
	assert.EqualValues(t, 1, calls.Load())
}

func TestToken_RedirectDoesNotReplayTheCallersToken(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	_, err := client(t, srv.URL, &http.Client{}).Token(context.Background(), "caller", resource)
	require.Error(t, err)
	assert.False(t, exchange.IsRefused(err))
	assert.False(t, leaked.Load())
}

func TestToken_ReusedPerCallerUntilNearExpiry(t *testing.T) {
	c, calls := idp(t, http.StatusOK, issued(300))
	ctx := context.Background()

	first, err := c.Token(ctx, "caller-a", resource)
	require.NoError(t, err)
	again, err := c.Token(ctx, "caller-a", resource)
	require.NoError(t, err)
	assert.Equal(t, first, again)

	other, err := c.Token(ctx, "caller-b", resource)
	require.NoError(t, err)
	assert.NotEqual(t, first, other, "per caller")
	assert.EqualValues(t, 2, calls.Load())
}

// gated is an IdP that holds every exchange until release is closed.
func gated(t *testing.T) (c *exchange.Client, calls *atomic.Int64, arrived chan struct{}, release chan struct{}) {
	t.Helper()
	calls = new(atomic.Int64)
	arrived, release = make(chan struct{}, 16), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		arrived <- struct{}{}
		<-release
		_, _ = fmt.Fprint(w, issued(300)(n))
	}))
	t.Cleanup(srv.Close)
	return client(t, srv.URL, nil), calls, arrived, release
}

func TestToken_ConcurrentCallersShareOneExchange(t *testing.T) {
	c, calls, arrived, release := gated(t)
	var wg sync.WaitGroup
	got := make([]string, 8)
	for i := range got {
		wg.Go(func() {
			token, err := c.Token(context.Background(), "caller", resource)
			assert.NoError(t, err)
			got[i] = token
		})
	}
	<-arrived
	close(release)
	wg.Wait()

	assert.EqualValues(t, 1, calls.Load())
	for _, token := range got {
		assert.Equal(t, "inner-1", token)
	}
}

func TestToken_CallerGivingUpDoesNotFailTheExchange(t *testing.T) {
	c, calls, arrived, release := gated(t)
	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		_, err := c.Token(ctx, "caller", resource)
		errs <- err
	}()
	<-arrived
	cancel()
	require.ErrorIs(t, <-errs, context.Canceled)
	close(release)

	require.Eventually(t, func() bool {
		token, err := c.Token(context.Background(), "caller", resource)
		return err == nil && token == "inner-1"
	}, time.Second, 10*time.Millisecond)
	assert.EqualValues(t, 1, calls.Load())
}

func TestToken_ShortLivedTokenIsNotReused(t *testing.T) {
	c, calls := idp(t, http.StatusOK, issued(20))
	for range 2 {
		_, err := c.Token(context.Background(), "caller", resource)
		require.NoError(t, err)
	}
	assert.EqualValues(t, 2, calls.Load())
}

// A long token is asked for by name and on every call; the reusable token
// for the same caller is another one.
func TestLongToken_IsAskedForOnEveryCall(t *testing.T) {
	var lifetimes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		lifetimes = append(lifetimes, r.PostForm.Get("lifetime"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"inner-%d","token_type":"Bearer","expires_in":900}`, len(lifetimes))
	}))
	t.Cleanup(srv.Close)
	c, ctx := client(t, srv.URL, nil), context.Background()

	short, err := c.Token(ctx, "caller", resource)
	require.NoError(t, err)
	long, err := c.LongAuthorization(ctx, "DPoP caller", resource)
	require.NoError(t, err)
	again, err := c.LongToken(ctx, "caller", resource)
	require.NoError(t, err)
	reused, err := c.Token(ctx, "caller", resource)
	require.NoError(t, err)

	assert.Equal(t, []string{"", "long", "long"}, lifetimes)
	assert.Equal(t, []string{"inner-1", "Bearer inner-2", "inner-3", "inner-1"}, []string{short, long, again, reused})
}

// A grant that issues no long tokens is this service's configuration.
func TestLongToken_OnlyTheCallersTokenIsRefused(t *testing.T) {
	c, _ := idp(t, http.StatusBadRequest, func(int64) string {
		return `{"error":"unauthorized_client","error_description":"This grant issues no long tokens."}`
	})
	_, err := c.LongToken(context.Background(), "caller", resource)
	require.ErrorContains(t, err, "no long tokens")
	assert.False(t, exchange.IsRefused(err))

	_, err = c.LongAuthorization(context.Background(), "Basic abc", resource)
	assert.True(t, exchange.IsRefused(err))
	_, err = c.LongToken(context.Background(), "", resource)
	assert.True(t, exchange.IsRefused(err))
}

func TestToken_RefusedCallerToken(t *testing.T) {
	c, _ := idp(t, http.StatusBadRequest, func(int64) string {
		return `{"error":"invalid_request","error_description":"The subject_token is invalid."}`
	})
	_, err := c.Token(context.Background(), "caller", resource)
	require.Error(t, err)
	assert.True(t, exchange.IsRefused(err))
	var marked interface{ TokenRejected() bool }
	require.ErrorAs(t, err, &marked)
	assert.True(t, marked.TokenRejected())
}

func TestToken_OnlyTheCallersTokenIsRefused(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{http.StatusBadRequest, `{"error":"unauthorized_client"}`},
		{http.StatusBadRequest, `{"error":"invalid_target"}`},
		{http.StatusUnauthorized, `{"error":"invalid_client"}`},
		{http.StatusTooManyRequests, ``},
		{http.StatusServiceUnavailable, ``},
	} {
		c, _ := idp(t, tc.status, func(int64) string { return tc.body })
		_, err := c.Token(context.Background(), "caller", resource)
		require.Error(t, err)
		assert.False(t, exchange.IsRefused(err), "%d %s", tc.status, tc.body)
	}
}

func TestAuthorization_NeedsAToken(t *testing.T) {
	_, err := client(t, "https://idp.invalid", nil).Authorization(context.Background(), "Basic abc", resource)
	assert.True(t, exchange.IsRefused(err))
}
