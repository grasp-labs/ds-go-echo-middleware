package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	sdkmodels "github.com/grasp-labs/ds-event-stream-go-sdk/models"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/internal/utils"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/adapters"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/interfaces"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/internal/models"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

// jwksWellKnownSuffix is appended to the issuer to locate the JWKS document.
const jwksWellKnownSuffix = "/oauth/.well-known/jwks.json"

type authenticator struct {
	issuers map[string]*jwksCache // each issuer whose tokens are taken, and its keys
	ids     identity
	dpop    *dpopVerifier
}

// newIssuers is the keys of Config.Issuer() and, while its tokens live, of
// Config.LegacyIssuer(). An issuer's token is verified with its own keys only.
func newIssuers(cfg interfaces.Config) (map[string]*jwksCache, error) {
	issuer := strings.TrimRight(cfg.Issuer(), "/")
	if issuer == "" {
		return nil, errors.New("config issuer is empty")
	}
	issuers := map[string]*jwksCache{issuer: newJWKSCache(issuer + jwksWellKnownSuffix)}
	if legacy := strings.TrimRight(cfg.LegacyIssuer(), "/"); legacy != "" && legacy != issuer {
		issuers[legacy] = newJWKSCache(legacy + jwksWellKnownSuffix)
	}
	return issuers, nil
}

// dpopError is a refusal the caller mends with its key (RFC 9449 §7.1).
type dpopError struct {
	code string
	err  error
}

func (e *dpopError) Error() string { return e.code + ": " + e.err.Error() }
func (e *dpopError) Unwrap() error { return e.err }

// AuthenticationMiddleware lets a request through only with a token that
// identity-server signed for this service. Nothing about it is optional:
//
//   - `iss` is Config.Issuer() or, after identity-server has moved,
//     Config.LegacyIssuer(), and the key is the one the token's `kid` names
//     in that issuer's JWKS;
//   - `aud` names Config.ResourceID() or, for a user or an app at a service
//     with a Config.LegacyResourceID(), the old domain: that id or
//     SharedAudience;
//   - a token bound to a key (`cnf.jkt`) comes as `Authorization: DPoP` with a
//     proof from that key for this request, and no other token does. A key
//     with too many fresh proofs is answered 429.
//
// The claims and the principal are then on the request context (requestctx).
func AuthenticationMiddleware(cfg interfaces.Config, logger interfaces.Logger, producer *adapters.ProducerAdapter, topic string) (echo.MiddlewareFunc, error) {
	issuers, err := newIssuers(cfg)
	if err != nil {
		return nil, err
	}
	ids, err := newIdentity(cfg)
	if err != nil {
		return nil, err
	}
	a := &authenticator{issuers: issuers, ids: ids, dpop: newDPoPVerifier(ids.url)}
	source := utils.CreateServicePrincipleID(cfg)

	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			r := c.Request()
			if r.Method == http.MethodOptions { // CORS preflight carries no token
				return next(c)
			}
			event := sdkmodels.EventJson{
				EventSource: source,
				CreatedBy:   source,
				Metadata:    map[string]string{},
				Timestamp:   time.Now().UTC(),
			}

			claims, principal, err := a.authenticate(r)
			if errors.Is(err, errProofBudget) {
				// The token and the proof are good: the caller is to slow down.
				logger.Warning(r.Context(), "Authentication refused: %v", err)
				return echo.ErrTooManyRequests
			}
			if err != nil {
				// A refused caller is not a failure of the service.
				logger.Warning(r.Context(), "Authentication failed: %v", err)
				challenge := ids.challenge(r)
				if proof, ok := errors.AsType[*dpopError](err); ok {
					challenge = fmt.Sprintf("DPoP algs=%q, error=%q", dpopAlg, proof.code)
				}
				c.Response().Header().Set(echo.HeaderWWWAuthenticate, challenge)

				// A refused caller has proved no tenant: TenantId stays unknown.
				event.Id = requestctx.GetOrNewRequestUUID(r.Context())
				event.RequestId = event.Id
				event.SessionId = requestctx.GetOrNewSessionUUID(r.Context())
				event.EventType = "login.failure"
				event.Payload = &map[string]any{
					"subject":     "",
					"path":        c.Path(),
					"user_agent":  r.UserAgent(),
					"remote_addr": r.RemoteAddr,
				}
				sendEventAsync(r.Context(), producer, logger, topic, event, event.EventType)
				return echo.ErrUnauthorized
			}

			ctx := requestctx.SetUserContext(r.Context(), claims)
			ctx = requestctx.SetPrincipal(ctx, principal)
			c.SetRequest(r.WithContext(ctx))

			payload := map[string]any{
				"subject":     claims.Sub,
				"cls":         principal.Kind,
				"jti":         claims.Jti.String(),
				"tenant_id":   principal.TenantID.String(),
				"path":        c.Path(),
				"user_agent":  r.UserAgent(),
				"remote_addr": r.RemoteAddr,
			}
			if claims.Act != nil {
				payload["act"] = claims.Act.Chain()
			}
			if claims.Run != nil {
				payload["agent_run_id"] = claims.Run.ID.String()
			}
			event.Id = uuid.New()
			event.TenantId = principal.TenantID
			event.RequestId = requestctx.GetOrNewRequestUUID(ctx)
			event.SessionId = requestctx.GetOrNewSessionUUID(ctx)
			event.EventType = "login.success"
			event.Payload = &payload
			if message := r.Header.Get("X-Message"); message != "" {
				event.Message = &message
			}
			sendEventAsync(ctx, producer, logger, topic, event, event.EventType)
			return next(c)
		}
	}, nil
}

// authenticate verifies the request's token and, when the token is bound to a
// key, its proof.
func (a *authenticator) authenticate(r *http.Request) (*models.Context, requestctx.Principal, error) {
	scheme, token, _ := strings.Cut(r.Header.Get(echo.HeaderAuthorization), " ")
	dpop := strings.EqualFold(scheme, "DPoP")
	if !dpop && !strings.EqualFold(scheme, "Bearer") {
		return nil, requestctx.Principal{}, errors.New("no Bearer or DPoP token")
	}
	token = strings.TrimSpace(token)

	claims := &models.Context{}
	// The claims are read before the key is asked for: `iss` picks the keys.
	key := func(t *jwt.Token) (any, error) { return a.key(t, claims.Iss) }
	if _, err := jwt.ParseWithClaims(token, claims, key); err != nil {
		return nil, requestctx.Principal{}, err
	}
	var err error
	switch {
	case !requestctx.ValidKind(claims.Cls):
		err = fmt.Errorf("cls %q is not a principal kind", claims.Cls)
	case !a.ids.names(claims):
		err = fmt.Errorf("aud %v does not name %q", claims.Aud, a.ids.resource)
	case dpop != (claims.Cnf != nil):
		// RFC 9449 §7.2: a bound token is no bearer token, and the reverse.
		err = &dpopError{"invalid_token", errors.New("a key-bound token, and no other, is sent as DPoP")}
	case dpop:
		if proof := a.dpop.verify(r, token, claims.Cnf.JKT); proof != nil {
			err = &dpopError{"invalid_dpop_proof", proof}
		}
	}
	if err != nil {
		return nil, requestctx.Principal{}, err
	}
	principal, err := requestctx.NewPrincipal(claims)
	return claims, principal, err
}

// key resolves the RSA key a token names by `kid`, among the keys of the
// issuer it claims. No other signing method is taken, so never alg:none or
// HS*, and no other issuer.
func (a *authenticator) key(t *jwt.Token, iss string) (any, error) {
	if _, ok := t.Method.(*jwt.SigningMethodRSA); !ok {
		return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
	}
	jwks, ok := a.issuers[iss]
	if !ok {
		return nil, fmt.Errorf("iss %q is not an issuer this service takes", iss)
	}
	kid, _ := t.Header["kid"].(string)
	return jwks.getKey(kid)
}
