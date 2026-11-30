package fakes

import "github.com/google/uuid"

type MockConfig struct {
	domain           string
	serviceGroup     string
	name             string
	version          string
	productID        uuid.UUID
	memoryLimitMB    int16
	issuer           string
	legacyIssuer     string
	resourceID       string
	legacyResourceID string
}

func (c *MockConfig) ProductID() uuid.UUID     { return c.productID }
func (c *MockConfig) Name() string             { return c.name }
func (c *MockConfig) MemoryLimitMB() int16     { return c.memoryLimitMB }
func (c *MockConfig) Domain() string           { return c.domain }
func (c *MockConfig) ServiceGroup() string     { return c.serviceGroup }
func (c *MockConfig) Version() string          { return c.version }
func (c *MockConfig) Issuer() string           { return c.issuer }
func (c *MockConfig) LegacyIssuer() string     { return c.legacyIssuer }
func (c *MockConfig) ResourceID() string       { return c.resourceID }
func (c *MockConfig) LegacyResourceID() string { return c.legacyResourceID }

// SetIssuer overrides the default issuer (test helper).
func (c *MockConfig) SetIssuer(iss string) { c.issuer = iss }

// SetLegacyIssuer sets the issuer identity-server had before (test helper).
func (c *MockConfig) SetLegacyIssuer(iss string) { c.legacyIssuer = iss }

// SetResourceID overrides the default resource id (test helper).
func (c *MockConfig) SetResourceID(id string) { c.resourceID = id }

// SetLegacyResourceID overrides the default legacy resource id (test helper).
func (c *MockConfig) SetLegacyResourceID(id string) { c.legacyResourceID = id }

func NewConfig(d, sg, n, v string, pid uuid.UUID, mb int16) *MockConfig {
	return &MockConfig{
		domain:           d,
		serviceGroup:     sg,
		name:             n,
		version:          v,
		productID:        pid,
		memoryLimitMB:    mb,
		issuer:           "https://auth.grasp-daas.com",
		resourceID:       "https://api.aic-project.com/api/" + n + "/v1",
		legacyResourceID: "https://grasp-daas.com/api/" + n + "/v1",
	}
}
