package middleware

import (
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/interfaces"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

const (
	headerRequestID = "X-Request-ID"
	headerSessionID = "X-Session-ID"
)

// RequestIDMiddleware propagates valid request and session UUIDs in canonical
// lowercase form, generating UUIDs for missing, zero or invalid values.
func RequestIDMiddleware(logger interfaces.Logger) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			req := c.Request()
			res := c.Response()

			// Request ID: ensure valid UUID
			requestID := normalizeOrNewUUID(req.Header.Get(headerRequestID))

			// Session ID: propagate always
			sessionID := normalizeOrNewUUID(req.Header.Get(headerSessionID))

			// Put IDs into context (preserve previously set values)
			ctx := requestctx.SetRequestID(req.Context(), requestID)
			ctx = requestctx.SetSessionID(ctx, sessionID)
			c.SetRequest(req.WithContext(ctx))

			// Expose via response headers
			res.Header().Set(headerRequestID, requestID)
			res.Header().Set(headerSessionID, sessionID)

			return next(c)
		}
	}
}

func normalizeOrNewUUID(value string) string {
	id, err := uuid.Parse(value)
	// Validate checks the wrapper characters that Parse skips.
	if err != nil || id == uuid.Nil || uuid.Validate(value) != nil {
		return uuid.NewString()
	}
	// Use the same lowercase, hyphenated ID in headers and logs for every accepted spelling.
	return id.String()
}
