package interfaces

import "github.com/google/uuid"

type Config interface {
	MemoryLimitMB() int16
	Domain() string
	ServiceGroup() string
	Version() string
	Name() string
	ProductID() uuid.UUID

	// Issuer is this environment's identity-server issuer URL
	// (e.g. "https://auth.grasp-daas.com"). The auth middleware enforces
	// token `iss` against it and derives the JWKS URI from it
	// ({Issuer}/oauth/.well-known/jwks.json).
	Issuer() string

	// LegacyIssuer is the issuer URL identity-server had before it moved, or
	// "" when it has not moved. Its tokens are taken, with its own JWKS,
	// until the last one has expired: clear it then.
	LegacyIssuer() string

	// ResourceID is this service's resource id: the URL it is served at
	// (e.g. "https://api.aic-project.com/api/iam/v1"), as the IdP's
	// allow-list names it. The auth middleware accepts a token whose `aud`
	// names it.
	ResourceID() string

	// LegacyResourceID is the URL the service is served at on the old domain
	// (e.g. "https://grasp-daas.com/api/iam/v1"), or "" if it never was. A
	// user's or an app's token may name it, or the old domain's shared
	// host, until that domain goes; an agent's never.
	LegacyResourceID() string
}
