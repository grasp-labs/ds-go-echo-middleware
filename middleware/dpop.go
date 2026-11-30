package middleware

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// DPoP proofs (RFC 9449 §4), held to what the IdP holds them to.
const (
	dpopType   = "dpop+jwt"
	dpopAlg    = "ES256"
	dpopMaxAge = 60 * time.Second
	dpopLeeway = 30 * time.Second
	dpopSweep  = time.Second // how often spent proofs are forgotten

	// Proofs remembered for one key, so a key that floods refuses itself and
	// no other, and in all, so memory is bounded.
	maxProofsByKey = 1_000
	maxProofs      = 100_000
)

var (
	errProofUsed = errors.New("the proof was used before")
	// errProofBudget: the proof is good, but too many are remembered to tell
	// whether it is new.
	errProofBudget = errors.New("too many proofs remembered")
)

type dpopClaims struct {
	jwt.RegisteredClaims
	HTM string `json:"htm"`
	HTU string `json:"htu"`
	ATH string `json:"ath"`
}

// dpopVerifier holds a key-bound token to its key: each request carries a
// proof that the key signed for that request and that token, once.
//
// "Once" is per process (RFC 9449 §11.1 leaves the scope to the server): each
// other replica takes a captured proof one more time while it is fresh.
type dpopVerifier struct {
	origin string // of the resource id: where callers address this service

	mu    sync.Mutex
	seen  map[string]map[[sha256.Size]byte]time.Time // key → proof → when it stops being acceptable
	count int
	swept time.Time
}

func newDPoPVerifier(resource *url.URL) *dpopVerifier {
	return &dpopVerifier{origin: origin(resource), seen: map[string]map[[sha256.Size]byte]time.Time{}}
}

// verify checks the request's proof for token, whose `cnf.jkt` is jkt
// (RFC 9449 §4.3 and §7.2).
func (d *dpopVerifier) verify(r *http.Request, token, jkt string) error {
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 {
		return errors.New("want one DPoP header")
	}
	var (
		claims     dpopClaims
		thumbprint string
	)
	_, err := jwt.ParseWithClaims(proofs[0], &claims, func(t *jwt.Token) (key any, err error) {
		if t.Header["typ"] != dpopType {
			return nil, errors.New("typ is not " + dpopType)
		}
		key, thumbprint, err = proofKey(t.Header["jwk"])
		return key, err
	}, jwt.WithValidMethods([]string{dpopAlg}))
	if err != nil {
		return err
	}

	now := time.Now()
	ath := sha256.Sum256([]byte(token))
	switch {
	case thumbprint != jkt:
		return errors.New("the proof's key is not the token's")
	case claims.HTM != r.Method:
		return errors.New("htm is not the request's method")
	case !d.addressed(claims.HTU, r):
		return errors.New("htu is not the request's URI")
	case claims.ATH != base64.RawURLEncoding.EncodeToString(ath[:]):
		return errors.New("ath is not the token's hash")
	case claims.IssuedAt == nil || claims.IssuedAt.Before(now.Add(-dpopMaxAge-dpopLeeway)) || claims.IssuedAt.After(now.Add(dpopLeeway)):
		return errors.New("iat is not fresh")
	case claims.ID == "":
		return errors.New("jti is missing")
	}
	return d.first(jkt, sha256.Sum256([]byte(claims.ID)), claims.IssuedAt.Add(dpopMaxAge+dpopLeeway), now)
}

// addressed reports whether htu is the request's URI, query and fragment
// aside. The origin is the resource id's: a proxy in front of the service
// changes the host it sees, not the one the caller signed. The path is the
// request's: a proxy must pass it on as the caller sent it.
func (d *dpopVerifier) addressed(htu string, r *http.Request) bool {
	u, err := url.Parse(htu)
	return err == nil && origin(u) == d.origin && u.EscapedPath() == r.URL.EscapedPath()
}

// first records a key's proof, or says why not: it was used before, or too
// many are remembered. A proof is remembered until it is too old to be
// accepted anyway.
func (d *dpopVerifier) first(jkt string, proof [sha256.Size]byte, until, now time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if now.Sub(d.swept) > dpopSweep {
		d.sweep(now)
	}
	if _, used := d.seen[jkt][proof]; used {
		return errProofUsed
	}
	if len(d.seen[jkt]) >= maxProofsByKey || d.count >= maxProofs {
		return errProofBudget
	}
	if d.seen[jkt] == nil {
		d.seen[jkt] = map[[sha256.Size]byte]time.Time{}
	}
	d.seen[jkt][proof] = until
	d.count++
	return nil
}

// sweep forgets the proofs too old to be accepted. d.mu is held.
func (d *dpopVerifier) sweep(now time.Time) {
	d.count = 0
	for jkt, proofs := range d.seen {
		maps.DeleteFunc(proofs, func(_ [sha256.Size]byte, end time.Time) bool { return !now.Before(end) })
		if len(proofs) == 0 {
			delete(d.seen, jkt)
		}
		d.count += len(proofs)
	}
	d.swept = now
}

// proofKey reads a proof's `jwk` header: a public P-256 key. It returns the
// key and its RFC 7638 thumbprint.
func proofKey(header any) (*ecdsa.PublicKey, string, error) {
	jwk, _ := header.(map[string]any)
	x, y := coordinate(jwk["x"]), coordinate(jwk["y"])
	if jwk["kty"] != "EC" || jwk["crv"] != "P-256" || jwk["d"] != nil || x == nil || y == nil {
		return nil, "", errors.New("jwk is not a public P-256 key")
	}
	key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), slices.Concat([]byte{4}, x, y))
	if err != nil {
		return nil, "", err
	}
	enc := base64.RawURLEncoding.EncodeToString
	sum := sha256.Sum256(fmt.Appendf(nil, `{"crv":"P-256","kty":"EC","x":%q,"y":%q}`, enc(x), enc(y)))
	return key, enc(sum[:]), nil
}

// coordinate decodes one P-256 coordinate: 32 bytes, base64url.
func coordinate(v any) []byte {
	s, _ := v.(string)
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(b) != 32 {
		return nil
	}
	return b
}

// origin is a URL's scheme and host, normalized (RFC 3986 §6.2).
func origin(u *url.URL) string {
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if port := u.Port(); port != "" && (scheme != "https" || port != "443") && (scheme != "http" || port != "80") {
		host += ":" + port
	}
	return scheme + "://" + host
}
