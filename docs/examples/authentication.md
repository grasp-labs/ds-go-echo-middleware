# Example: authentication

What the middleware checks is in the [guide](../middleware-guide.md#-4-authentication).
This is the wiring, and it is the same in every service.

## 1. Accept tokens

```go
// Public: the RFC 9728 document, registered before the auth chain.
if err := middleware.RegisterProtectedResource(e, cfg, []string{"read", "write"}); err != nil {
	return err
}

authMW, err := middleware.AuthenticationMiddleware(cfg, logger, kafka.Producer(), kafka.ComplianceTopicID())
if err != nil {
	return err // no issuer, or no resource id: the service does not start
}
e.Use(authMW)
```

`cfg.ResourceID()` is the URL the service is served at, and
`cfg.LegacyResourceID()` the one on the old domain. While both live, mount the
routes under the path of each; in prod the two paths are the same.

For JSON logging, pass `logctx.Adapter{Logger: logger}` as the logger and
register the [global logging chain](../middleware-guide.md#logging).

## 2. Read the principal

The principal is on the request `context.Context`, so service and repository
layers read it too:

```go
import "github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"

p, ok := requestctx.GetPrincipal(ctx)
if !ok {
	return echo.ErrUnauthorized
}
```

| Field | Holds |
| ----- | ----- |
| `Kind` | `user`, `app` or `agent`, from `cls`. Branch on it by name: "not a user" is not "an app". |
| `ID` | `sub`: the user's email, the app's client id, or the agent's id |
| `TenantID` | from `rsc` |
| `Roles` | `rol`; advisory only |
| `JTI` | the token's id, for audit |
| `Act` | the services acting for `ID`, the current one first (`Act.Chain()`) |
| `Run` | the agent's run: id, version, requester, accountable, posture, fence, and its parent and root run |

`p.Actor()` is who makes the call: the service in `act` when one acts for the
principal, otherwise the principal itself. It comes from the token alone; no
header or body field says who acts.

The claims themselves, `cnf` included, are `requestctx.GetUserContext(ctx)`.

## 3. Call the next service

A service never passes on the token it was called with. It exchanges it for one
addressed to the service it calls (RFC 8693), and authenticates to the IdP with
its workload's identity, not a secret:

```go
import (
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/exchange"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/exchange/awsidentity"
)

awsCfg, err := awsconfig.LoadDefaultConfig(ctx)
if err != nil {
	return err
}
tokens, err := exchange.New(cfg.Issuer(), clientID, awsidentity.Assertion(awsCfg), nil)
if err != nil {
	return err
}

// Per outbound call: the inbound header in, a header for the callee out.
authorization, err := tokens.Authorization(ctx, c.Request().Header.Get("Authorization"), fileResourceID)
switch {
case exchange.IsRefused(err):
	return echo.ErrUnauthorized // the caller's token is the cause
case err != nil:
	return err // this service's grant, its budget, or the IdP
}
req.Header.Set("Authorization", authorization)
```

A call that queues work asks for a long token, so that the callee can still
act for the caller when the work runs:

```go
authorization, err := tokens.LongAuthorization(ctx, c.Request().Header.Get("Authorization"), fetchResourceID)
```

It is good for up to 15 minutes, never past the caller's login or run, and is
exchanged on every call. The service's grant must issue long tokens
(Token-Exchange-Contract §3.1). Use it for that call alone.

The task role needs `sts:GetWebIdentityToken` for the IdP's issuer, and the
client needs a workload identity and an `act` grant at the IdP that lists the
callee: `identity-server`'s `docs/walkthrough/Add-A-Platform-Service.md`.

Another platform is another `exchange.Assertion`: a function that returns the
JWT that platform issues for the workload, with the IdP's issuer as audience.
