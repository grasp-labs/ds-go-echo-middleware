# Middleware guide

How to install and use the `ds-go-echo-middleware` package in another Go project.

## ✅ 1. Install via go get

Requires Go 1.27.3 or newer.

This module is published at major version **v4** (the path includes `/v4`):

```bash
go get github.com/grasp-labs/ds-go-echo-middleware/v4@latest
```

This will:

- Add the dependency to your `go.mod`
- Download the module from GitHub
- Lock to the specified version

### Upgrading from v3

v4 has one way to authenticate, and no switches:

| v3 | v4 |
| -- | -- |
| import path `.../v3/...` | `.../v4/...` |
| `AuthenticationMiddleware(cfg, logger, publicKeyPEM, producer, topic, opts...)` | `AuthenticationMiddleware(cfg, logger, producer, topic)` |
| `WithJWKS()`, a static PEM, `ParseRSAPublicKey` | gone: the key always comes from the issuer's JWKS, by `kid` |
| `WithAudience()`, `WithSharedAudience()` | gone: `Config.ResourceID()` is required and `aud` is always checked |
| `Config.APICache()` | gone; `Config.ResourceID()`, `Config.LegacyResourceID()` and `Config.LegacyIssuer()` are new |
| `RegisterProtectedResource(e, prefix, meta)`, `ResourceMetadata` | `RegisterProtectedResource(e, cfg, scopes)`, which can fail |
| `AuthorizationMiddleware` (entitlement API) | gone: authorize with `ds-go-iam-middleware` |
| `c.Get("userContext")`, `c.Get("Authorization")` | gone: `requestctx.GetUserContext(ctx)`, and `exchange` for the next call |
| `exchange.New(issuer, clientID, clientSecret, httpClient)` | `exchange.New(issuer, clientID, assertion, httpClient)`, which can fail |

A service that upgrades must be called with tokens whose `aud` names its
resource id, or, by users and apps only and while it has a legacy id, the old
domain. See
[`examples/authentication.md`](./examples/authentication.md).

## ✅ 2. Import and Use in Your Project

In your Echo project:

```go
import (
	"log/slog"
	"os"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/logctx"
	"github.com/labstack/echo/v4"
)

logger := logctx.New(os.Stdout)
slog.SetDefault(logger)
legacyLogger := logctx.Adapter{Logger: logger}

e := echo.New()
e.IPExtractor = echo.ExtractIPDirect()

// Build the authentication middleware (an error if the issuer or resource id is missing).
authMW, err := middleware.AuthenticationMiddleware(cfg, legacyLogger, producer, complianceTopic)
if err != nil {
	log.Fatal(err)
}

// Apply middleware
e.Use(middleware.RequestIDMiddleware(legacyLogger))
e.Use(middleware.RequestLogger(logger))
e.Use(middleware.Recover(logger))
e.Use(authMW)
e.Use(middleware.AuditMiddleware(cfg, legacyLogger, producer, auditTopic))
```

Register request IDs, logging, and recovery globally before CORS and route middleware
so public endpoints, missing routes, preflights, and rejected requests receive logs.
The extractor above records the direct peer. For deployments that use a proxy to
supply the client IP, configure Echo v4's extractor for your trusted proxy ranges.
See the [Echo IP address guide](https://echo.labstack.com/guide/ip-address/).

### Current middleware signatures

```go
func RequestIDMiddleware(logger interfaces.Logger) echo.MiddlewareFunc
func RequestLogger(logger *slog.Logger) echo.MiddlewareFunc
func Recover(logger *slog.Logger) echo.MiddlewareFunc
func AuthenticationMiddleware(cfg interfaces.Config, logger interfaces.Logger, producer *adapters.ProducerAdapter, topic string) (echo.MiddlewareFunc, error)
func RegisterProtectedResource(e *echo.Echo, cfg interfaces.Config, scopes []string) error
func AuditMiddleware(cfg interfaces.Config, logger interfaces.Logger, producer *adapters.ProducerAdapter, topic string) echo.MiddlewareFunc
func UsageMiddleware(cfg interfaces.Config, logger interfaces.Logger, producer *adapters.ProducerAdapter, topic string) echo.MiddlewareFunc
func LocaleMiddleware(def string) echo.MiddlewareFunc
func APIKeyMiddleware(logger interfaces.Logger, validKeys []string) (echo.MiddlewareFunc, error)
```

## ✅ 3. Interfaces you must implement

- `interfaces.Logger` — logging behavior
- `interfaces.Config` — service config values (incl. `Issuer()`, `LegacyIssuer()`, `ResourceID()` and `LegacyResourceID()`, see below)
- `interfaces.Producer` — emit Kafka/audit events

`interfaces.Config` names the two parties to every token. A service's id is the
URL it is served at:

| Accessor | Returns | prod | dev |
| -------- | ------- | ---- | --- |
| `Issuer()` | this environment's identity-server | `https://auth.grasp-daas.com` | `https://auth-dev.grasp-daas.com` |
| `LegacyIssuer()` | the issuer identity-server had before it moved, or `""` | `""` | `""` |
| `ResourceID()` | this service | `https://api.aic-project.com/api/{name}/{version}` | `https://api-dev.aic-project.com/api/{name}/{version}` |
| `LegacyResourceID()` | this service on the old domain, or `""` if it never was there | `https://grasp-daas.com/api/{name}/{version}` | `https://grasp-daas.com/api/{name}-dev/{version}` |

Both ids are on the IdP's allow-list. While the old domain lives, a service
mounts its routes under the path of each: in dev the two differ.

The issuer moves in three steps, with no token refused: every service sets
`Issuer()` to the new URL and `LegacyIssuer()` to the old; identity-server
starts signing as the new one; once the last token of the old one has expired,
every service clears `LegacyIssuer()`. Identity-server must serve its JWKS at
the new URL before the first step.

See [`examples/interface-example-config.md`](./examples/interface-example-config.md)
for a full `Config` implementation.

## ✅ 4. Authentication

The rules are `identity-server`'s contracts (`docs/contracts/`); this is what
the middleware holds every request to:

- **Issuer and key.** `iss` is `Issuer()` or, when set, `LegacyIssuer()`. RS256,
  with the key the token's `kid` names in that issuer's
  `{iss}/oauth/.well-known/jwks.json`, never another's. A rotated key is picked
  up at runtime.
- **Kind.** `cls` is `user`, `app` or `agent`.
- **Expiry.** `exp` is required: a token without one is refused.
- **Audience.** `aud` names `ResourceID()`. At a service with a
  `LegacyResourceID()`, a user's or an app's token may name the old domain
  instead: that id or the shared host (`middleware.SharedAudience`). An agent's
  never may, and a service without a legacy id takes neither.
- **Key-bound tokens (DPoP, RFC 9449).** A token with `cnf.jkt` is accepted only
  as `Authorization: DPoP <token>` with a `DPoP` proof: ES256, from the key with
  that thumbprint, for this request's method and URI (`htu` is the resource
  id's origin and the request path), with `ath` the token's hash, an `iat` no
  older than 60 s, and a `jti` not seen before. A token without `cnf` is
  accepted only as `Bearer`.
  - **The path is the caller's.** A proxy in front of the service may change
    the host, not the path: one that strips a prefix makes every proof fail.
  - **Replay is tracked per process.** A captured proof is good once more at
    each other replica while it is fresh (90 s). RFC 9449 §11.1 allows this; a
    service that cannot accept it needs a store its replicas share.
  - **A key has a budget.** One key may have 1,000 fresh proofs remembered, and
    the process 100,000; past either the answer is 429, and only for that key
    unless the process is full.
- **Refusal.** 401 with `WWW-Authenticate`: `Bearer resource_metadata="…"`, or
  `DPoP algs="ES256", error="…"` when the key binding is what failed.

`middleware.RegisterProtectedResource(e, cfg, scopes)` publishes the RFC 9728
document the challenge points at; see
[`oauth_protected_resource_middleware_contract.md`](./oauth_protected_resource_middleware_contract.md).

Wiring, the principal and calling the next service:
[`examples/authentication.md`](./examples/authentication.md).

## Logging

`logctx.New(output)` creates an INFO-level JSON logger. The adapter in the startup
example connects it to the existing printf-style middleware API. Pass the request
context to `InfoContext`, `WarnContext`, or `ErrorContext`. The logger adds
`request_id` from that context, so omit it from `logger.With(...)` and the log
call itself. When authentication supplies a
principal, logs also include `cls` (`user`, `app` or `agent`), `principal_id`, and `tenant_id`
from `requestctx.GetPrincipal`.

```go
logger.InfoContext(c.Request().Context(), "item saved", "item_id", id)
```

`RequestLogger` records the final status, `duration_ms`, and full `uri`, including
query parameters. Statuses below 500 use INFO; 5xx use ERROR. `Recover` logs the
panic and stack before returning the error to the outer request logger.

For background work, create one context per run and pass it to logs and database
operations. It receives `job_name` and a fresh `run_id`:

```go
runCtx := logctx.WithJobRun(ctx, "expiry_sweep")
logger.InfoContext(runCtx, "expiry sweep started")
```

To configure format, level, or attributes, wrap a handler with `NewHandler`:

```go
handler := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelDebug})
logger := slog.New(logctx.NewHandler(handler))
```

### GORM logging

Use `adapter/gormlog` from this module when opening the database:

```go
gormlog.HideScanParameters()
db, err := gorm.Open(dialector, &gorm.Config{Logger: gormlog.New(logger)})
```

Defaults log errors and queries slower than 200 ms, ignore record-not-found
errors, and hide bound parameters in ordinary queries. Modify GORM's native
config to override these defaults.

```go
sqlConfig := gormlog.DefaultConfig()
sqlConfig.SlowThreshold = 500 * time.Millisecond
sqlLogger := gormlog.NewWithConfig(logger, sqlConfig)
```

`NewWithConfig` uses the complete config, including zero and `false` values.
The slog handler controls formatting. GORM's `Colorful` setting is unused.
Call `HideScanParameters` once during application startup, before any GORM queries
run. It replaces GORM's process-wide recorder filter to omit bound values from
`Scan` SQL logs. Applications that already own a recorder filter can omit bound
values there. `ParameterizedQueries` controls ordinary queries.
Use `db.WithContext(ctx)` so SQL records share request or job correlation fields.

## 🧪 Optional: Local Replace for Development

If you're working on the middleware locally and want to test it in another project without publishing a release:

```go
// In your consuming project's go.mod:
replace github.com/grasp-labs/ds-go-echo-middleware/v4 => ../ds-go-echo-middleware
```

This will make Go use your local copy instead of pulling from GitHub.
