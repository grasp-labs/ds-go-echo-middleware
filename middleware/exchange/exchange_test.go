package exchange_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grasp-labs/ds-go-echo-middleware/v3/middleware/exchange"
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
		id, secret, ok := r.BasicAuth()
		require.True(t, ok)
		assert.Equal(t, "tools", id)
		assert.Equal(t, "s3cret", secret)
		assert.Equal(t, "urn:ietf:params:oauth:grant-type:token-exchange", r.PostForm.Get("grant_type"))
		assert.Equal(t, "urn:ietf:params:oauth:token-type:access_token", r.PostForm.Get("subject_token_type"))
		assert.Equal(t, resource, r.PostForm.Get("resource"))
		assert.NotEmpty(t, r.PostForm.Get("subject_token"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body(n))
	}))
	t.Cleanup(srv.Close)
	return exchange.New(srv.URL+"/", "tools", "s3cret", nil), &calls
}

func issued(expiresIn int) func(int64) string {
	return func(n int64) string {
		return fmt.Sprintf(`{"access_token":"inner-%d","token_type":"Bearer","expires_in":%d}`, n, expiresIn)
	}
}

func TestAuthorization_ExchangesTheCallersToken(t *testing.T) {
	c, _ := idp(t, http.StatusOK, issued(300))
	got, err := c.Authorization(context.Background(), "Bearer caller", resource)
	require.NoError(t, err)
	assert.Equal(t, "Bearer inner-1", got)
}

func TestToken_RedirectDoesNotReplayTheCallersToken(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Store(true) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	_, err := exchange.New(srv.URL, "tools", "s3cret", &http.Client{}).Token(context.Background(), "caller", resource)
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
	return exchange.New(srv.URL, "tools", "s3cret", nil), calls, arrived, release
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

func TestAuthorization_NeedsABearer(t *testing.T) {
	c := exchange.New("https://idp.invalid", "tools", "s3cret", nil)
	_, err := c.Authorization(context.Background(), "Basic abc", resource)
	assert.True(t, exchange.IsRefused(err))
}
