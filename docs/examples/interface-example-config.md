# 🧩 Example: Config Struct Implementation

How to implement a `Config` struct that satisfies `interfaces.Config`.

---

## ✅ Interface Recap

```go
type Config interface {
	MemoryLimitMB() int16
	Domain() string
	ServiceGroup() string
	Version() string
	Name() string
	ProductID() uuid.UUID
	Issuer() string           // this env's identity-server issuer URL
	LegacyIssuer() string     // the one it had before it moved, or ""
	ResourceID() string       // the URL this service is served at
	LegacyResourceID() string // the same on the old domain, or ""
}
```

> **`Issuer()`** returns this environment's identity-server issuer (e.g.
> `https://auth.grasp-daas.com`). The authentication middleware enforces the
> token `iss` against it and reads the signing keys from
> `{Issuer}/oauth/.well-known/jwks.json`.
>
> **`LegacyIssuer()`** returns `""` until identity-server moves to a new URL.
> From then until the last token of the old issuer has expired it returns the
> old URL, and those tokens are taken with the old issuer's own keys.
>
> **`ResourceID()`** returns the URL this service is served at (e.g.
> `https://api.aic-project.com/api/your-service/v1`), which is the id the IdP's
> allow-list names it by. The middleware accepts a token whose `aud` names it.
>
> **`LegacyResourceID()`** returns the URL on the old domain (e.g.
> `https://grasp-daas.com/api/your-service/v1`), or `""` for a service that was
> never there. A user's or an app's token may name it, or the old domain's
> shared host; an agent's never.

## 📦 config.go (Example Implementation)

```go
package config

import "github.com/google/uuid"

// AppConfig implements the Config interface and holds service configuration.
type AppConfig struct {
	domain           string
	serviceGroup     string
	name             string
	version          string
	productID        uuid.UUID
	memoryLimitMB    int16
	issuer           string
	resourceID       string
	legacyResourceID string
}

// NewAppConfig constructs a new AppConfig instance with required fields.
func NewAppConfig(domain, serviceGroup, name, version string, productID uuid.UUID, limit int16, issuer, resourceID, legacyResourceID string) *AppConfig {
	return &AppConfig{
		domain:           domain,
		serviceGroup:     serviceGroup,
		name:             name,
		version:          version,
		productID:        productID,
		memoryLimitMB:    limit,
		issuer:           issuer,
		resourceID:       resourceID,
		legacyResourceID: legacyResourceID,
	}
}

func (c *AppConfig) Domain() string           { return c.domain }
func (c *AppConfig) ServiceGroup() string     { return c.serviceGroup }
func (c *AppConfig) Name() string             { return c.name }
func (c *AppConfig) Version() string          { return c.version }
func (c *AppConfig) ProductID() uuid.UUID     { return c.productID }
func (c *AppConfig) MemoryLimitMB() int16     { return c.memoryLimitMB }
func (c *AppConfig) Issuer() string           { return c.issuer }
func (c *AppConfig) LegacyIssuer() string     { return "" } // until identity-server moves
func (c *AppConfig) ResourceID() string       { return c.resourceID }
func (c *AppConfig) LegacyResourceID() string { return c.legacyResourceID }
```

## 📦 main.go (Usage Example)

```go
package main

import (
	"github.com/google/uuid"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware"
	"yourapp/config"
)

func main() {
	cfg := config.NewAppConfig(
		"dp",
		"core",
		"your-service",
		"v1.0.0-alpha-1",
		uuid.MustParse("11111111-1111-1111-1111-111111111111"),
		1024,
		"https://auth.grasp-daas.com",                     // issuer (per environment)
		"https://api.aic-project.com/api/your-service/v1", // resource id (per environment)
		"https://grasp-daas.com/api/your-service/v1",      // legacy resource id (per environment)
	)

	// Pass cfg into middleware setup
	// authMW, err := middleware.AuthenticationMiddleware(cfg, logger, producer, topic)
}
```
