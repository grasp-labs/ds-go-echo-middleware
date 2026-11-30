package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

type Context struct {
	Iss string    `json:"iss"` // Issuer
	Sub string    `json:"sub"` // Subject
	Aud []string  `json:"aud"` // Audience (accepts JSON string or string[]; see UnmarshalJSON)
	Exp float64   `json:"exp"` // Expiration time timestamp
	Nbf float64   `json:"nbf"` // Not before timestamp
	Iat float64   `json:"iat"` // Issued At
	Jti uuid.UUID `json:"jti"` // JWT id claim provides a unique identifier for the JWT.
	// Custom claims
	Ver string   `json:"ver"`           // Version
	Cls string   `json:"cls"`           // Classification (user, app or agent)
	Rsc string   `json:"rsc"`           // Resource (tenantId:tenantName)
	Rol []string `json:"rol"`           // Roles (array of strings)
	Act *Actor   `json:"act,omitempty"` // Who acts for sub (exchanged tokens only)
	Run *Run     `json:"run,omitempty"` // The agent's run (cls=agent only)
}

// Actor is the RFC 8693 §4.1 `act` claim: the party acting for the subject,
// nesting the actor before it.
type Actor struct {
	Sub string `json:"sub"`
	Act *Actor `json:"act,omitempty"`
}

// Chain lists the actors, the current one first.
func (a *Actor) Chain() []string {
	var subs []string
	for ; a != nil; a = a.Act {
		subs = append(subs, a.Sub)
	}
	return subs
}

// Run is an agent token's run.
type Run struct {
	ID          uuid.UUID `json:"id"`
	Version     int       `json:"version"`
	OwnerID     string    `json:"owner_id,omitempty"`
	Requester   string    `json:"requester"`
	Accountable string    `json:"accountable"`
	Posture     string    `json:"posture,omitempty"` // plan | execute (run token)
	Fence       string    `json:"fence,omitempty"`   // hex SHA-256 of the fence (run token)
}

// UnmarshalJSON normalizes the `aud` claim, which per RFC 7519 §4.1.3 may be
// encoded as either a single string or an array of strings, into Aud []string.
// All other fields decode normally.
func (c *Context) UnmarshalJSON(data []byte) error {
	type alias Context // avoid recursing into this method
	aux := struct {
		Aud json.RawMessage `json:"aud"`
		*alias
	}{alias: (*alias)(c)}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	c.Aud = nil
	if len(aux.Aud) == 0 || string(aux.Aud) == "null" {
		return nil
	}
	var arr []string
	if err := json.Unmarshal(aux.Aud, &arr); err == nil {
		c.Aud = arr
		return nil
	}
	var s string
	if err := json.Unmarshal(aux.Aud, &s); err != nil {
		return fmt.Errorf("aud claim is neither string nor string array: %w", err)
	}
	c.Aud = []string{s}
	return nil
}

func (c Context) GetTenantId() (uuid.UUID, error) {
	parts := strings.Split(c.Rsc, ":")
	if len(parts) < 2 || parts[0] == "" {
		return uuid.Nil, errors.New("rsc field is empty or malformed")
	}
	tenantId, err := uuid.Parse(parts[0])
	if err != nil {
		return uuid.Nil, fmt.Errorf("error parsing tenant ID: %w", err)
	}
	return tenantId, nil
}

func (c Context) GetTenantName() string {
	return strings.Split(c.Rsc, ":")[1]
}

func (c Context) Repr(input string) string {
	var b strings.Builder
	for _, r := range input {
		if (r >= 'a' && r <= 'z') || unicode.IsSpace(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// jwt.Claims. Time getters return nil: exp/nbf/iat are enforced by Valid with
// clock-skew leeway, which jwt runs through Validate.
func (c Context) GetExpirationTime() (*jwt.NumericDate, error) { return nil, nil }
func (c Context) GetNotBefore() (*jwt.NumericDate, error)      { return nil, nil }
func (c Context) GetIssuedAt() (*jwt.NumericDate, error)       { return nil, nil }
func (c Context) GetIssuer() (string, error)                   { return c.Iss, nil }
func (c Context) GetSubject() (string, error)                  { return c.Sub, nil }
func (c Context) GetAudience() (jwt.ClaimStrings, error)       { return c.Aud, nil }
func (c Context) Validate() error                              { return c.Valid() }

// clockSkewLeewaySeconds is the tolerance applied to exp/nbf/iat to absorb
// small clock differences between the IdP and this service (contract: ≤ 60s).
const clockSkewLeewaySeconds = 30

func (c Context) Valid() error {
	now := time.Now().Unix()
	// Convert float timestamps to int64 for comparison
	exp := int64(c.Exp)
	nbf := int64(c.Nbf)
	iat := int64(c.Iat)

	// Validate expiration (exp), allowing a small leeway for clock skew.
	if exp != 0 && now > exp+clockSkewLeewaySeconds {
		return errors.New("token has expired")
	}

	// Validate not before (nbf)
	if nbf != 0 && now < nbf-clockSkewLeewaySeconds {
		return errors.New("token not yet valid")
	}

	// Validate issued at (iat)
	if iat != 0 && now < iat-clockSkewLeewaySeconds {
		return errors.New("token issued in the future")
	}

	// NOTE: issuer (`iss`) is enforced per-environment in the auth middleware
	// against Config.Issuer(); it is intentionally not hardcoded here.

	if c.Sub == "" {
		return errors.New("invalid sub")
	}

	// Validate resource (rsc)
	rsc := strings.Split(c.Rsc, ":")
	if len(rsc) != 2 {
		return errors.New("invalid resource")
	}
	_, err := uuid.Parse(rsc[0])
	if err != nil {
		return errors.New("invalid resource")
	}

	if c.Cls == "agent" && (c.Run == nil || c.Run.ID == uuid.Nil || c.Run.Accountable == "") {
		return errors.New("invalid run")
	}

	return nil
}
