package middleware

import (
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"

	sdkmodels "github.com/grasp-labs/ds-event-stream-go-sdk/models"
	"github.com/grasp-labs/ds-go-commonmodels/v3/commonmodels/enum/status"

	"github.com/grasp-labs/ds-go-echo-middleware/v4/internal/utils"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/adapters"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/interfaces"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

// UsageMiddleware reports usage to Kafka unless the handler returns an error or HTTP status >= 400.
func UsageMiddleware(cfg interfaces.Config, logger interfaces.Logger, producer *adapters.ProducerAdapter, topic string) echo.MiddlewareFunc {
	return func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			request := c.Request()
			startTimestamp := time.Now().UTC()

			// Call the actual handler
			callErr := next(c)
			if callErr != nil || c.Response().Status >= http.StatusBadRequest {
				return callErr
			}

			// The claims AuthenticationMiddleware left on the request
			claims := requestctx.GetUserContext(c.Request().Context())
			if claims == nil {
				logger.Error(request.Context(), "Missing or invalid userContext")
				// If usercontext is invalid (any scenario) - eject
				return WrapErr(c, "unauthorized")
			}

			endTimestamp := time.Now().UTC()

			// Parse (or generate) request ID set by RequestID middleware
			requestID := requestctx.GetOrNewRequestUUID(c.Request().Context())
			sessionID := requestctx.GetOrNewSessionUUID(c.Request().Context())

			tenantID, err := claims.GetTenantId()
			if err != nil {
				logger.Error(c.Request().Context(), "invalid tenant_id from userContext: %s", claims.Rsc)
				return err
			}

			// Optional owner ID from header
			var ownerID *string
			if val := request.Header.Get("X-Owner-ID"); val != "" {
				ownerID = &val
			}

			// Optional message from header
			var message *string
			if val := request.Header.Get("X-Message"); val != "" {
				message = &val
			}

			source := utils.CreateServicePrincipleID(cfg)
			event := sdkmodels.EventJson{
				Id:          uuid.New(),
				RequestId:   requestID,
				SessionId:   sessionID,
				TenantId:    tenantID,
				OwnerId:     ownerID,
				Timestamp:   startTimestamp,
				EventType:   "usage.report",
				EventSource: source,
				CreatedBy:   source,
				Metadata:    map[string]string{},
				Message:     message,
				Payload: &map[string]any{
					"product_id":   cfg.ProductID(),
					"memory_mb":    cfg.MemoryLimitMB(),
					"start_time":   startTimestamp,
					"end_time":     endTimestamp,
					"status":       status.Draft,
					"user_id":      claims.Sub,
					"service_name": cfg.Name(),
				},
			}

			sendEventAsync(request.Context(), producer, logger, topic, event, "usage.report")

			return callErr
		}
	}
}
