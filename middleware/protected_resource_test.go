package middleware_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/internal/fakes"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware"
)

const (
	testResource = "https://api.aic-project.com/api/test-svc/v1"
	testLegacy   = "https://grasp-daas.com/api/test-svc/v1"
	testIssuer   = "https://auth.grasp-daas.com"
	testPrefix   = "/api/test-svc/v1"
)

// ---------- helpers ----------

// newPRMApp registers the discovery surface of the test service, whose config
// set may change, and a route that answers 401.
func newPRMApp(t *testing.T, set func(*fakes.MockConfig)) *echo.Echo {
	t.Helper()
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	if set != nil {
		set(cfg)
	}
	e := echo.New()
	require.NoError(t, middleware.RegisterProtectedResource(e, cfg, []string{"read", "write"}))
	e.GET("/protected/", func(echo.Context) error { return echo.ErrUnauthorized })
	return e
}

func getAt(e *echo.Echo, host, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func resourceOf(t *testing.T, rec *httptest.ResponseRecorder) any {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body["resource"]
}

func challengeFor(resource string) string {
	return `Bearer resource_metadata="` + resource + middleware.WellKnownProtectedResourcePath + `"`
}

// ---------- metadata ----------

func TestProtectedResource_DocumentIsPublic(t *testing.T) {
	rec := getAt(newPRMApp(t, nil), "api.aic-project.com", testPrefix+middleware.WellKnownProtectedResourcePath)

	require.Equal(t, http.StatusOK, rec.Code, "no token is needed")
	assert.Equal(t, "*", rec.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "public, max-age=3600", rec.Header().Get("Cache-Control"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert.Equal(t, testResource, body["resource"])
	assert.Equal(t, []any{testIssuer}, body["authorization_servers"])
	assert.Equal(t, []any{"header"}, body["bearer_methods_supported"])
	assert.Equal(t, []any{"read", "write"}, body["scopes_supported"])
	assert.Equal(t, []any{"ES256"}, body["dpop_signing_alg_values_supported"])
}

func TestProtectedResource_NamesTheIDTheRequestWasSentTo(t *testing.T) {
	e := newPRMApp(t, nil)

	for host, want := range map[string]string{
		"api.aic-project.com": testResource,
		"grasp-daas.com":      testLegacy,
		"GRASP-DaaS.com:443":  testLegacy,
		"10.0.0.7:8080":       testResource,
	} {
		t.Run(host, func(t *testing.T) {
			assert.Equal(t, want, resourceOf(t, getAt(e, host, testPrefix+middleware.WellKnownProtectedResourcePath)))

			rec := getAt(e, host, "/protected/")
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, challengeFor(want), rec.Header().Get("WWW-Authenticate"))
		})
	}
}

func TestProtectedResource_IsServedUnderEachIDsPath(t *testing.T) {
	const legacy = "https://grasp-daas.com/api/test-svc-dev/v1"
	e := newPRMApp(t, func(c *fakes.MockConfig) { c.SetLegacyResourceID(legacy) })

	wellKnown := middleware.WellKnownProtectedResourcePath
	assert.Equal(t, testResource, resourceOf(t, getAt(e, "api-dev.aic-project.com", testPrefix+wellKnown)))
	assert.Equal(t, legacy, resourceOf(t, getAt(e, "grasp-daas.com", "/api/test-svc-dev/v1"+wellKnown)))
}

func TestProtectedResource_WithoutALegacyIDThereIsOne(t *testing.T) {
	e := newPRMApp(t, func(c *fakes.MockConfig) { c.SetLegacyResourceID("") })

	rec := getAt(e, "grasp-daas.com", testPrefix+middleware.WellKnownProtectedResourcePath)
	assert.Equal(t, testResource, resourceOf(t, rec))
}

func TestProtectedResource_NeedsItsIDs(t *testing.T) {
	for name, set := range map[string]func(*fakes.MockConfig){
		"no resource id":               func(c *fakes.MockConfig) { c.SetResourceID("") },
		"legacy id off the old domain": func(c *fakes.MockConfig) { c.SetLegacyResourceID("https://example.com/api/test-svc/v1") },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
			set(cfg)
			assert.Error(t, middleware.RegisterProtectedResource(echo.New(), cfg, nil))
		})
	}
}

// ---------- 401 challenge ----------

func TestProtectedResource_Non401HasNoChallenge(t *testing.T) {
	rec := getAt(newPRMApp(t, nil), "api.aic-project.com", "/missing/")

	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Empty(t, rec.Header().Get("WWW-Authenticate"))
}

func TestProtectedResource_PriorErrorHandlerInvoked(t *testing.T) {
	e := echo.New()
	priorCalled := false
	e.HTTPErrorHandler = func(_ error, c echo.Context) {
		priorCalled = true
		_ = c.String(http.StatusUnauthorized, "prior handler")
	}
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	require.NoError(t, middleware.RegisterProtectedResource(e, cfg, nil))
	e.GET("/protected/", func(echo.Context) error { return echo.ErrUnauthorized })

	rec := getAt(e, "api.aic-project.com", "/protected/")
	assert.True(t, priorCalled, "prior HTTPErrorHandler must still be called")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}
