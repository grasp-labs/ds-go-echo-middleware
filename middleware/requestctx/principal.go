package requestctx

import (
	"context"

	"github.com/google/uuid"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/claims"
)

// Principal kinds, derived from the token's `cls` claim.
const (
	KindUser  = "user"  // sub is a human's email
	KindApp   = "app"   // sub is an app's client_id
	KindAgent = "agent" // sub is an agent's id; Run is set
)

// Principal is the normalized identity extracted from a verified token. It is
// the same shape for every kind; branch on Kind only for routes limited to
// some kinds.
type Principal struct {
	Kind     string        // "user" | "app" | "agent"
	ID       string        // sub: email (user), client_id (app) or agent id (agent)
	TenantID uuid.UUID     // parsed from rsc (substring before the first ':')
	Roles    []string      // rol: coarse flags, advisory only
	JTI      uuid.UUID     // token id, for audit
	Act      *claims.Actor // the service acting for ID, if any
	Run      *claims.Run   // the agent's run (agent only)
}

// Actor is the party making a call.
type Actor struct {
	Kind string // "user" | "app" | "agent"
	ID   string
}

// Actor is who makes this call, as the token alone proves it: the service
// named in `act` when one acts for the principal, otherwise the principal
// itself. No header or body field says who acts.
func (p Principal) Actor() Actor {
	if p.Act != nil {
		return Actor{Kind: KindApp, ID: p.Act.Sub}
	}
	return Actor{Kind: p.Kind, ID: p.ID}
}

// ValidKind reports whether cls is a recognized principal kind.
func ValidKind(cls string) bool {
	return cls == KindUser || cls == KindApp || cls == KindAgent
}

// NewPrincipal builds a Principal from verified claims. The tenant id is parsed
// from rsc; an error there is returned so the caller can reject the token.
func NewPrincipal(c *claims.Context) (Principal, error) {
	tenantID, err := c.GetTenantId()
	if err != nil {
		return Principal{}, err
	}
	return Principal{
		Kind:     c.Cls,
		ID:       c.Sub,
		TenantID: tenantID,
		Roles:    c.Rol,
		JTI:      c.Jti,
		Act:      c.Act,
		Run:      c.Run,
	}, nil
}

var principalKey ctxKey = "principal"

// GetPrincipal returns the normalized principal from context, if present.
func GetPrincipal(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	p, ok := ctx.Value(principalKey).(Principal)
	return p, ok
}

// SetPrincipal stores the normalized principal in the context.
func SetPrincipal(ctx context.Context, p Principal) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, principalKey, p)
}
