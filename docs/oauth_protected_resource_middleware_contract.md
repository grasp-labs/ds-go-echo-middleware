# Contract: OAuth Protected Resource discovery in `ds-go-echo-middleware`

**Implements:** RFC 9728 (Protected Resource Metadata) and the RFC 6750 §3 /
RFC 9449 §7.1 `WWW-Authenticate` challenge.
**Consumers:** every Grasp API service.

The IdP publishes the authorization-server half of discovery (RFC 8414, JWKS).
Each resource server publishes its own half: a metadata document and a 401
challenge that points at it. That half is the same in every service, so it
lives here; a service supplies only its `Config`.

What a token must be to pass is not in this document: see the
[guide](./middleware-guide.md#-4-authentication) and `identity-server`'s
`docs/contracts/`.

## 1. Surface

```go
const WellKnownProtectedResourcePath = "/.well-known/oauth-protected-resource"

func RegisterProtectedResource(e *echo.Echo, cfg interfaces.Config, scopes []string) error
```

Call it once, on the root echo instance, before the auth chain. It fails when
`Config.ResourceID()` is not an absolute URL or `Config.LegacyResourceID()` is
not on the old domain.

## 2. Behaviour

A service has one id, the URL it is served at, and until the old domain goes a
second one there. Discovery answers for the id the request was sent to: the
legacy id on the old domain's host, the resource id on any other. RFC 9728 §3.3
has the client check that.

**Metadata** — `GET {path of the id}/.well-known/oauth-protected-resource`, for
each id:

- 200, `application/json`, public: never behind the auth chain.
- `Access-Control-Allow-Origin: *` and `Cache-Control: public, max-age=3600`.
- Body: `resource` (the id), `authorization_servers: [Config.Issuer()]`,
  `scopes_supported`, `bearer_methods_supported: ["header"]` and
  `dpop_signing_alg_values_supported: ["ES256"]`.

**Challenge** — every 401:

- `WWW-Authenticate: Bearer resource_metadata="{id}/.well-known/oauth-protected-resource"`,
  for a missing token and an invalid one alike.
- `AuthenticationMiddleware` sets it on its own refusals. When a key-bound
  token fails on its binding it sets
  `DPoP algs="ES256", error="invalid_token" | "invalid_dpop_proof"` instead.
- `RegisterProtectedResource` wraps `e.HTTPErrorHandler` to add the `Bearer`
  challenge to any other 401 that carries none. It calls the handler it wraps,
  leaves a challenge already set, and touches no other status.

The host only picks which id discovery names. Which tokens pass is decided by
`aud` alone.

## 3. Wiring

```go
if err := mw.RegisterProtectedResource(e, cfg, []string{"read", "write"}); err != nil {
	return err
}
```

| Env  | `ResourceID()`                                      | `LegacyResourceID()`                           | Issuer                            |
| ---- | --------------------------------------------------- | ---------------------------------------------- | --------------------------------- |
| prod | `https://api.aic-project.com/api/ai-gateway/v1`     | `https://grasp-daas.com/api/ai-gateway/v1`     | `https://auth.grasp-daas.com`     |
| dev  | `https://api-dev.aic-project.com/api/ai-gateway/v1` | `https://grasp-daas.com/api/ai-gateway-dev/v1` | `https://auth-dev.grasp-daas.com` |

Both ids must be on the IdP's `OAUTH_RESOURCE_ALLOWLIST`.
