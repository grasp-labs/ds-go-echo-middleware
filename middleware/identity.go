package middleware

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/interfaces"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/internal/models"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

// SharedAudience is the old domain: the host a token names when it was issued
// for no service in particular. A user or an app may reach a service that is
// on the old domain by it; an agent never does. It goes once every caller asks
// for the service it calls.
const SharedAudience = "https://grasp-daas.com"

// identity is what a service answers to: its resource id and, until the old
// domain goes, the id it has there. Each is a URL the service is served at.
type identity struct {
	resource  string
	legacy    string // "" for a service that was never on the old domain
	url       *url.URL
	legacyURL *url.URL
}

func newIdentity(cfg interfaces.Config) (identity, error) {
	id := identity{resource: cfg.ResourceID(), legacy: cfg.LegacyResourceID()}
	var err error
	if id.url, err = url.Parse(id.resource); err != nil || id.url.Scheme == "" || id.url.Host == "" {
		return id, fmt.Errorf("config resource id %q is not an absolute URL", id.resource)
	}
	if id.legacy == "" {
		return id, nil
	}
	if id.legacyURL, err = url.Parse(id.legacy); err != nil || !strings.HasPrefix(id.legacy, SharedAudience+"/") {
		return id, fmt.Errorf("config legacy resource id %q is not under %s", id.legacy, SharedAudience)
	}
	return id, nil
}

// names reports whether a token is for this service. It is by the resource
// id. A service on the old domain also takes a user's or an app's token that
// names the old domain: its legacy id or SharedAudience.
func (id identity) names(c *models.Context) bool {
	if slices.Contains(c.Aud, id.resource) {
		return true
	}
	return id.legacy != "" && c.Cls != requestctx.KindAgent &&
		(slices.Contains(c.Aud, id.legacy) || slices.Contains(c.Aud, SharedAudience))
}

// of is the id the request was sent to: the legacy one on the old domain. The
// Host header is the caller's word, so it picks what discovery says and
// nothing else.
func (id identity) of(r *http.Request) string {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if id.legacyURL != nil && strings.EqualFold(host, id.legacyURL.Hostname()) {
		return id.legacy
	}
	return id.resource
}

// challenge is the RFC 6750 §3 challenge for a request without a good token:
// where the metadata of the id it was sent to is.
func (id identity) challenge(r *http.Request) string {
	return fmt.Sprintf("Bearer resource_metadata=%q", id.of(r)+WellKnownProtectedResourcePath)
}
