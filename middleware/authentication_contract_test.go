package middleware_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/internal/fakes"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/adapters"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

const testKid = "k1"

// testKey is the IdP's signing key, made once: RSA keys are slow to make.
var testKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
})

// newIDP serves the IdP's JWKS and returns its issuer.
func newIDP(t *testing.T) string {
	t.Helper()
	return newIDPWithKey(t, testKey())
}

// newIDPWithKey is an IdP that signs with key.
func newIDPWithKey(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	pub := key.PublicKey
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/.well-known/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": testKid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// tokenOpts controls minting of a test JWT. The zero value is a user's token
// for this service.
type tokenOpts struct {
	iss   string
	key   *rsa.PrivateKey // nil is testKey
	cls   string          // "-" omits the claim
	kid   string          // "-" omits the header
	sub   string
	rsc   string
	aud   any // nil is this service
	exp   time.Time
	noExp bool
	act   map[string]any
	run   map[string]any
	cnf   map[string]any
}

func mintToken(t *testing.T, issuer string, o tokenOpts) string {
	t.Helper()
	now := time.Now()
	claims := jwt.MapClaims{
		"iss": cmpOr(o.iss, issuer),
		"sub": cmpOr(o.sub, "test-user@example.com"),
		"rsc": cmpOr(o.rsc, uuid.New().String()+":test-tenant"),
		"aud": o.aud,
		"exp": float64(now.Add(time.Hour).Unix()),
		"nbf": float64(now.Add(-time.Minute).Unix()),
		"iat": float64(now.Add(-time.Minute).Unix()),
		"jti": uuid.New().String(),
	}
	if o.aud == nil {
		claims["aud"] = []string{testResource}
	}
	if !o.exp.IsZero() {
		claims["exp"] = float64(o.exp.Unix())
	}
	if o.noExp {
		delete(claims, "exp")
	}
	if cls := cmpOr(o.cls, "user"); cls != "-" {
		claims["cls"] = cls
	}
	for name, claim := range map[string]map[string]any{"act": o.act, "run": o.run, "cnf": o.cnf} {
		if claim != nil {
			claims[name] = claim
		}
	}

	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	if kid := cmpOr(o.kid, testKid); kid != "-" {
		tok.Header["kid"] = kid
	}
	key := o.key
	if key == nil {
		key = testKey()
	}
	signed, err := tok.SignedString(key)
	require.NoError(t, err)
	return signed
}

func cmpOr(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}

// newAuthApp builds an echo instance behind AuthenticationMiddleware for the
// given issuer, exposing /me (echoes the principal) and /protected/.
func newAuthApp(t *testing.T, issuer string, set ...func(*fakes.MockConfig)) *echo.Echo {
	t.Helper()
	e := echo.New()
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	cfg.SetIssuer(issuer)
	for _, s := range set {
		s(cfg)
	}
	producer := &adapters.ProducerAdapter{Producer: &fakes.MockProducer{}}

	authMW, err := middleware.AuthenticationMiddleware(cfg, &fakes.MockLogger{}, producer, "ds.test.v1")
	require.NoError(t, err)
	e.Use(authMW)

	e.Any("/protected/", func(c echo.Context) error { return c.NoContent(http.StatusOK) })
	e.GET("/me", func(c echo.Context) error {
		p, ok := requestctx.GetPrincipal(c.Request().Context())
		if !ok {
			return c.NoContent(http.StatusInternalServerError)
		}
		body := map[string]string{
			"kind":   p.Kind,
			"id":     p.ID,
			"tenant": p.TenantID.String(),
			"act":    strings.Join(p.Act.Chain(), ","),
			"actor":  p.Actor().Kind + ":" + p.Actor().ID,
		}
		if p.Run != nil {
			body["run"] = p.Run.ID.String()
			body["accountable"] = p.Run.Accountable
			body["root"] = p.Run.RootID.String()
		}
		return c.JSON(http.StatusOK, body)
	})
	return e
}

func doGet(t *testing.T, e *echo.Echo, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func me(t *testing.T, e *echo.Echo, token string) map[string]string {
	t.Helper()
	rec := doGet(t, e, "/me", token)
	require.Equal(t, http.StatusOK, rec.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	return body
}

func testRun() map[string]any {
	return map[string]any{
		"id":          uuid.New().String(),
		"version":     3,
		"requester":   "kari@acme.no",
		"accountable": "kari@acme.no",
	}
}

// ---------- configuration ----------

func TestAuthN_NeedsIssuerAndResourceID(t *testing.T) {
	producer := &adapters.ProducerAdapter{Producer: &fakes.MockProducer{}}
	for name, set := range map[string]func(*fakes.MockConfig){
		"no issuer":             func(c *fakes.MockConfig) { c.SetIssuer("") },
		"no resource id":        func(c *fakes.MockConfig) { c.SetResourceID("") },
		"resource id is a path": func(c *fakes.MockConfig) { c.SetResourceID("/api/test-svc/v1") },
		"legacy id off the old domain": func(c *fakes.MockConfig) {
			c.SetLegacyResourceID("https://grasp-daas.com.example/api/test-svc/v1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
			set(cfg)
			_, err := middleware.AuthenticationMiddleware(cfg, &fakes.MockLogger{}, producer, "ds.test.v1")
			assert.Error(t, err)
		})
	}
}

// ---------- token ----------

func TestAuthN_AcceptsUserAndApp(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	for _, cls := range []string{"user", "app"} {
		rec := doGet(t, e, "/protected/", mintToken(t, issuer, tokenOpts{cls: cls}))
		assert.Equal(t, http.StatusOK, rec.Code, "cls=%s", cls)
	}
}

func TestAuthN_RejectsToken(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	hs256, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "x"}).SignedString([]byte("secret"))
	require.NoError(t, err)

	for name, token := range map[string]string{
		"no token":        "",
		"not a JWT":       "opaque",
		"not RSA":         hs256,
		"unknown cls":     mintToken(t, issuer, tokenOpts{cls: "robot"}),
		"no cls":          mintToken(t, issuer, tokenOpts{cls: "-"}),
		"another issuer":  mintToken(t, issuer, tokenOpts{iss: "https://auth-dev.grasp-daas.com"}),
		"unknown kid":     mintToken(t, issuer, tokenOpts{kid: "unknown"}),
		"no kid":          mintToken(t, issuer, tokenOpts{kid: "-"}),
		"expired":         mintToken(t, issuer, tokenOpts{exp: time.Now().Add(-5 * time.Minute)}),
		"no exp":          mintToken(t, issuer, tokenOpts{noExp: true}),
		"malformed rsc":   mintToken(t, issuer, tokenOpts{rsc: "not-a-uuid:acme"}),
		"another service": mintToken(t, issuer, tokenOpts{aud: []string{"https://grasp-daas.com/api/other/v1"}}),
		"no aud":          mintToken(t, issuer, tokenOpts{aud: []string{}}),
	} {
		t.Run(name, func(t *testing.T) {
			rec := doGet(t, e, "/protected/", token)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			want := `Bearer resource_metadata="` + testResource + middleware.WellKnownProtectedResourcePath + `"`
			assert.Equal(t, want, rec.Header().Get("WWW-Authenticate"))
		})
	}
}

func TestAuthN_ARefusedCallerIsLoggedAsAWarning(t *testing.T) {
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	cfg.SetIssuer(newIDP(t))
	logger := &fakes.MockLogger{}
	authMW, err := middleware.AuthenticationMiddleware(cfg, logger, &adapters.ProducerAdapter{Producer: &fakes.MockProducer{}}, "ds.test.v1")
	require.NoError(t, err)
	e := echo.New()
	e.Use(authMW)
	e.GET("/protected/", func(c echo.Context) error { return c.NoContent(http.StatusOK) })

	assert.Equal(t, http.StatusUnauthorized, doGet(t, e, "/protected/", "").Code)
	_, warning, failure := logger.Levels()
	assert.True(t, warning)
	assert.False(t, failure, "a refused caller is not a failure of the service")
}

func TestAuthN_PreflightCarriesNoToken(t *testing.T) {
	e := newAuthApp(t, newIDP(t))
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/protected/", nil))
	assert.Equal(t, http.StatusOK, rec.Code)
}

func TestAuthN_LeewayToleratesSmallSkew(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	// Expired 10s ago — within the 30s leeway → still accepted.
	tok := mintToken(t, issuer, tokenOpts{exp: time.Now().Add(-10 * time.Second)})
	assert.Equal(t, http.StatusOK, doGet(t, e, "/protected/", tok).Code)
}

// ---------- audience ----------

func TestAuthN_Audience(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	for name, tc := range map[string]struct {
		cls  string
		aud  any
		want int
	}{
		"own resource":            {"user", []string{testResource}, http.StatusOK},
		"own resource as string":  {"user", testResource, http.StatusOK},
		"own resource among more": {"app", []string{"https://grasp-daas.com/api/other/v1", testResource}, http.StatusOK},
		"shared host, user":       {"user", []string{middleware.SharedAudience}, http.StatusOK},
		"shared host, app":        {"app", []string{middleware.SharedAudience}, http.StatusOK},
		"shared host, agent":      {"agent", []string{middleware.SharedAudience}, http.StatusUnauthorized},
		"legacy id, user":         {"user", []string{testLegacy}, http.StatusOK},
		"legacy id, app":          {"app", []string{testLegacy}, http.StatusOK},
		"legacy id, agent":        {"agent", []string{testLegacy}, http.StatusUnauthorized},
		"own resource, agent":     {"agent", []string{testResource}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			tok := mintToken(t, issuer, tokenOpts{cls: tc.cls, aud: tc.aud, run: testRun()})
			assert.Equal(t, tc.want, doGet(t, e, "/protected/", tok).Code)
		})
	}
}

func TestAuthN_AServiceNeverOnTheOldDomainIsNamedByItsResourceIDOnly(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer, func(c *fakes.MockConfig) { c.SetLegacyResourceID("") })

	for name, tc := range map[string]struct {
		aud  string
		want int
	}{
		"own resource": {testResource, http.StatusOK},
		"legacy id":    {testLegacy, http.StatusUnauthorized},
		"shared host":  {middleware.SharedAudience, http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			for _, cls := range []string{"user", "app"} {
				tok := mintToken(t, issuer, tokenOpts{cls: cls, aud: []string{tc.aud}})
				assert.Equal(t, tc.want, doGet(t, e, "/protected/", tok).Code, "cls=%s", cls)
			}
		})
	}
}

// ---------- issuer ----------

func TestAuthN_AfterTheIssuerMovedTheOldOnesTokensAreTakenWithItsOwnKeys(t *testing.T) {
	oldKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	issuer, legacy := newIDP(t), newIDPWithKey(t, oldKey)
	e := newAuthApp(t, issuer, func(c *fakes.MockConfig) { c.SetLegacyIssuer(legacy + "/") })

	for name, tc := range map[string]struct {
		opts tokenOpts
		want int
	}{
		"issuer":                           {tokenOpts{}, http.StatusOK},
		"legacy issuer":                    {tokenOpts{iss: legacy, key: oldKey}, http.StatusOK},
		"issuer, the legacy one's key":     {tokenOpts{key: oldKey}, http.StatusUnauthorized},
		"legacy issuer, the issuer's key":  {tokenOpts{iss: legacy}, http.StatusUnauthorized},
		"another issuer, the issuer's key": {tokenOpts{iss: "https://auth.example.com"}, http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, doGet(t, e, "/protected/", mintToken(t, issuer, tc.opts)).Code)
		})
	}
}

func TestAuthN_ChallengeNamesTheIDTheRequestWasSentTo(t *testing.T) {
	e := newAuthApp(t, newIDP(t))

	for host, want := range map[string]string{"api.aic-project.com": testResource, "grasp-daas.com": testLegacy} {
		rec := getAt(e, host, "/protected/")
		assert.Equal(t, http.StatusUnauthorized, rec.Code)
		assert.Equal(t, challengeFor(want), rec.Header().Get("WWW-Authenticate"))
	}
}

// ---------- principal ----------

func TestAuthN_PrincipalOnContext(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	tenant := uuid.New()
	body := me(t, e, mintToken(t, issuer, tokenOpts{cls: "app", sub: "client-123", rsc: tenant.String() + ":Acme: Oslo"}))
	assert.Equal(t, "app", body["kind"])
	assert.Equal(t, "client-123", body["id"])
	assert.Equal(t, tenant.String(), body["tenant"], "a tenant name may hold ':'")
	assert.Equal(t, "app:client-123", body["actor"])
}

func TestAuthN_ActorIsTheServiceThatActs(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	body := me(t, e, mintToken(t, issuer, tokenOpts{
		sub: "kari@acme.no",
		act: map[string]any{"sub": "tools", "act": map[string]any{"sub": "ai-gateway"}},
	}))
	assert.Equal(t, "user", body["kind"])
	assert.Equal(t, "tools,ai-gateway", body["act"])
	assert.Equal(t, "app:tools", body["actor"])
}

// ---------- audit and usage ----------

func TestAuthN_AnAuthenticatedRequestIsAuditedAndReported(t *testing.T) {
	issuer := newIDP(t)
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	cfg.SetIssuer(issuer)
	logger := &fakes.MockLogger{}
	audit, usage := &fakes.MockProducer{}, &fakes.MockProducer{}

	authMW, err := middleware.AuthenticationMiddleware(cfg, logger, &adapters.ProducerAdapter{Producer: &fakes.MockProducer{}}, "ds.test.v1")
	require.NoError(t, err)
	e := echo.New()
	e.Use(
		authMW,
		middleware.AuditMiddleware(cfg, logger, &adapters.ProducerAdapter{Producer: audit}, "audit"),
		middleware.UsageMiddleware(cfg, logger, &adapters.ProducerAdapter{Producer: usage}, "usage"),
	)
	e.GET("/protected/", func(c echo.Context) error { return c.NoContent(http.StatusOK) })

	rec := doGet(t, e, "/protected/", mintToken(t, issuer, tokenOpts{}))
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.True(t, audit.WaitForSend(time.Second), "an authenticated request is audited")
	assert.True(t, usage.WaitForSend(time.Second), "an authenticated request reports usage")
}

// ---------- agent ----------

func TestAuthN_AcceptsAgent(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	agent, run := uuid.New().String(), testRun()
	run["parent_id"], run["root_id"] = uuid.New().String(), uuid.New().String()
	body := me(t, e, mintToken(t, issuer, tokenOpts{cls: "agent", sub: agent, run: run}))
	assert.Equal(t, "agent", body["kind"])
	assert.Equal(t, "agent:"+agent, body["actor"])
	assert.Equal(t, run["id"], body["run"])
	assert.Equal(t, run["root_id"], body["root"])
	assert.Equal(t, "kari@acme.no", body["accountable"])
}

func TestAuthN_RejectsAgentWithoutAWholeRun(t *testing.T) {
	issuer := newIDP(t)
	e := newAuthApp(t, issuer)

	orphan := testRun()
	orphan["parent_id"] = uuid.New().String()
	for name, run := range map[string]map[string]any{
		"no run":          nil,
		"empty run":       {"version": 1},
		"parent, no root": orphan,
	} {
		t.Run(name, func(t *testing.T) {
			tok := mintToken(t, issuer, tokenOpts{cls: "agent", sub: uuid.New().String(), run: run})
			assert.Equal(t, http.StatusUnauthorized, doGet(t, e, "/protected/", tok).Code)
		})
	}
}
