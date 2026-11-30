package middleware_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testURI = "https://api.aic-project.com/protected/"

var b64 = base64.RawURLEncoding.EncodeToString

// worker holds a run token bound to its key.
type worker struct {
	key   *ecdsa.PrivateKey
	jwk   map[string]any
	token string
}

func newWorker(t *testing.T, issuer string) *worker {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	point, err := key.PublicKey.Bytes() // 0x04 ‖ X ‖ Y
	require.NoError(t, err)
	x, y := b64(point[1:33]), b64(point[33:])
	jkt := sha256.Sum256(fmt.Appendf(nil, `{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, x, y))
	return &worker{
		key: key,
		jwk: map[string]any{"kty": "EC", "crv": "P-256", "x": x, "y": y},
		token: mintToken(t, issuer, tokenOpts{
			cls: "agent", sub: uuid.New().String(), run: testRun(), cnf: map[string]any{"jkt": b64(jkt[:])},
		}),
	}
}

// proof signs a DPoP proof for GET testURI with the worker's token; change
// alters its header and claims before it is signed.
func (w *worker) proof(t *testing.T, change func(header, claims map[string]any)) string {
	t.Helper()
	ath := sha256.Sum256([]byte(w.token))
	claims := jwt.MapClaims{
		"jti": uuid.New().String(),
		"htm": http.MethodGet,
		"htu": testURI,
		"iat": time.Now().Unix(),
		"ath": b64(ath[:]),
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodES256, claims)
	tok.Header["typ"] = "dpop+jwt"
	tok.Header["jwk"] = w.jwk
	if change != nil {
		change(tok.Header, claims)
	}
	signed, err := tok.SignedString(w.key)
	require.NoError(t, err)
	return signed
}

func doDPoP(e *echo.Echo, target, authorization string, proofs ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Authorization", authorization)
	for _, p := range proofs {
		req.Header.Add("DPoP", p)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func TestDPoP_AcceptsABoundTokenWithItsProof(t *testing.T) {
	issuer := newIDP(t)
	e, w := newAuthApp(t, issuer), newWorker(t, issuer)

	rec := doDPoP(e, "/protected/?page=2", "DPoP "+w.token, w.proof(t, nil))
	assert.Equal(t, http.StatusOK, rec.Code, "the query is not part of htu")

	rec = doDPoP(e, "/protected/", "dpop "+w.token, w.proof(t, func(_, claims map[string]any) {
		claims["htu"] = "HTTPS://API.aic-project.com:443/protected/?page=2#top"
	}))
	assert.Equal(t, http.StatusOK, rec.Code, "htu is compared normalized")
}

func TestDPoP_AProofIsGoodOnce(t *testing.T) {
	issuer := newIDP(t)
	e, w := newAuthApp(t, issuer), newWorker(t, issuer)

	proof := w.proof(t, nil)
	assert.Equal(t, http.StatusOK, doDPoP(e, "/protected/", "DPoP "+w.token, proof).Code)
	assert.Equal(t, http.StatusUnauthorized, doDPoP(e, "/protected/", "DPoP "+w.token, proof).Code)
}

func TestDPoP_AKeyThatFloodsIsToldToSlowDownAndNoOtherIs(t *testing.T) {
	issuer := newIDP(t)
	e, w := newAuthApp(t, issuer), newWorker(t, issuer)

	code := http.StatusOK
	for range 10_000 {
		if code = doDPoP(e, "/protected/", "DPoP "+w.token, w.proof(t, nil)).Code; code != http.StatusOK {
			break
		}
	}
	assert.Equal(t, http.StatusTooManyRequests, code)

	other := newWorker(t, issuer)
	assert.Equal(t, http.StatusOK, doDPoP(e, "/protected/", "DPoP "+other.token, other.proof(t, nil)).Code)
}

func TestDPoP_ABoundTokenIsNoBearerToken(t *testing.T) {
	issuer := newIDP(t)
	e, w := newAuthApp(t, issuer), newWorker(t, issuer)

	for name, authorization := range map[string]string{
		"bound token as Bearer": "Bearer " + w.token,
		"unbound token as DPoP": "DPoP " + mintToken(t, issuer, tokenOpts{}),
	} {
		t.Run(name, func(t *testing.T) {
			rec := doDPoP(e, "/protected/", authorization, w.proof(t, nil))
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, `DPoP algs="ES256", error="invalid_token"`, rec.Header().Get("WWW-Authenticate"))
		})
	}
}

func TestDPoP_RejectsProof(t *testing.T) {
	issuer := newIDP(t)
	e, w := newAuthApp(t, issuer), newWorker(t, issuer)
	other := newWorker(t, issuer)

	set := func(key string, value any) func(_, claims map[string]any) {
		return func(_, claims map[string]any) { claims[key] = value }
	}
	header := func(key string, value any) func(header, _ map[string]any) {
		return func(header, _ map[string]any) { header[key] = value }
	}
	ath := sha256.Sum256([]byte(w.token))
	rs256, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"jti": "1"}).SignedString(testKey())
	require.NoError(t, err)

	for name, proofs := range map[string][]string{
		"no proof":    nil,
		"two proofs":  {w.proof(t, nil), w.proof(t, nil)},
		"not a JWT":   {"opaque"},
		"not ES256":   {rs256},
		"another key": {other.proof(t, set("ath", b64(ath[:])))},
		"forged jwk":  {other.proof(t, func(h, claims map[string]any) { h["jwk"], claims["ath"] = w.jwk, b64(ath[:]) })},
		"typ":         {w.proof(t, header("typ", "JWT"))},
		"no jwk":      {w.proof(t, header("jwk", nil))},
		"private jwk": {w.proof(t, func(h, _ map[string]any) {
			h["jwk"] = map[string]any{"kty": "EC", "crv": "P-256", "x": w.jwk["x"], "y": w.jwk["y"], "d": "AA"}
		})},
		"htm":             {w.proof(t, set("htm", http.MethodPost))},
		"htu host":        {w.proof(t, set("htu", "https://evil.example/protected/"))},
		"htu old domain":  {w.proof(t, set("htu", "https://grasp-daas.com/protected/"))},
		"htu scheme":      {w.proof(t, set("htu", "http://api.aic-project.com/protected/"))},
		"htu path":        {w.proof(t, set("htu", "https://api.aic-project.com/me"))},
		"htu path prefix": {w.proof(t, set("htu", "https://api.aic-project.com/api/test-svc/v1/protected/"))},
		"ath":             {w.proof(t, set("ath", b64([]byte("another token"))))},
		"no ath":          {w.proof(t, func(_, claims map[string]any) { delete(claims, "ath") })},
		"stale":           {w.proof(t, set("iat", time.Now().Add(-2*time.Minute).Unix()))},
		"from the future": {w.proof(t, set("iat", time.Now().Add(2*time.Minute).Unix()))},
		"no iat":          {w.proof(t, func(_, claims map[string]any) { delete(claims, "iat") })},
		"no jti":          {w.proof(t, func(_, claims map[string]any) { delete(claims, "jti") })},
	} {
		t.Run(name, func(t *testing.T) {
			rec := doDPoP(e, "/protected/", "DPoP "+w.token, proofs...)
			assert.Equal(t, http.StatusUnauthorized, rec.Code)
			assert.Equal(t, `DPoP algs="ES256", error="invalid_dpop_proof"`, rec.Header().Get("WWW-Authenticate"))
		})
	}
}
