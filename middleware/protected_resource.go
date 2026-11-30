package middleware

import (
	"net/http"
	"strings"

	"github.com/labstack/echo/v4"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/interfaces"
)

// WellKnownProtectedResourcePath is the RFC 9728 metadata path, served under
// the path of each id the service answers to.
const WellKnownProtectedResourcePath = "/.well-known/oauth-protected-resource"

// RegisterProtectedResource wires a service's RFC 9728 discovery surface:
//
//  1. Serves GET {path of the id}{WellKnownProtectedResourcePath} (public, no
//     auth, CORS "*", Cache-Control "public, max-age=3600") for
//     Config.ResourceID() and Config.LegacyResourceID(). The document names
//     the id the request was sent to, as RFC 9728 §3.3 has the client check.
//  2. Wraps e.HTTPErrorHandler so every 401 carries
//     WWW-Authenticate: Bearer resource_metadata="{that id}{WellKnownProtectedResourcePath}".
//
// Call once, on the root echo instance, before routes are served. The metadata
// routes must NOT be behind the auth chain. scopes is advisory.
func RegisterProtectedResource(e *echo.Echo, cfg interfaces.Config, scopes []string) error {
	ids, err := newIdentity(cfg)
	if err != nil {
		return err
	}
	issuer := strings.TrimRight(cfg.Issuer(), "/")
	document := func(c echo.Context) error {
		c.Response().Header().Set(echo.HeaderAccessControlAllowOrigin, "*")
		c.Response().Header().Set("Cache-Control", "public, max-age=3600")
		return c.JSON(http.StatusOK, map[string]any{
			"resource":                          ids.of(c.Request()),
			"authorization_servers":             []string{issuer},
			"bearer_methods_supported":          []string{"header"},
			"scopes_supported":                  scopes,
			"dpop_signing_alg_values_supported": []string{dpopAlg},
		})
	}
	e.GET(ids.url.Path+WellKnownProtectedResourcePath, document)
	if ids.legacyURL != nil && ids.legacyURL.Path != ids.url.Path {
		e.GET(ids.legacyURL.Path+WellKnownProtectedResourcePath, document)
	}

	base := e.HTTPErrorHandler // capture (default or already-wrapped)
	e.HTTPErrorHandler = func(err error, c echo.Context) {
		// A challenge already set (a DPoP one, by the auth middleware) stands.
		if he, ok := err.(*echo.HTTPError); ok &&
			he.Code == http.StatusUnauthorized && !c.Response().Committed &&
			c.Response().Header().Get(echo.HeaderWWWAuthenticate) == "" {
			c.Response().Header().Set(echo.HeaderWWWAuthenticate, ids.challenge(c.Request()))
		}
		base(err, c)
	}
	return nil
}
