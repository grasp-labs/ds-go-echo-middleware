package middleware_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	sdkmodels "github.com/grasp-labs/ds-event-stream-go-sdk/models"
	"github.com/grasp-labs/ds-event-stream-go-sdk/v2/dskafka"
	"github.com/grasp-labs/ds-event-stream-go-sdk/v2/models"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/internal/fakes"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/adapters"
	"github.com/grasp-labs/ds-go-echo-middleware/v4/middleware/requestctx"
)

// sealedSender stands in for the v2 Kafka producer.
type sealedSender chan *models.SealedEvent

func (s sealedSender) SendEvent(_ context.Context, _ string, event *models.SealedEvent, _ ...dskafka.Header) error {
	s <- event
	return nil
}

func (s sealedSender) Close() error { return nil }

// next is the event that was sent, as a consumer reads it.
func (s sealedSender) next(t *testing.T) models.EventJson {
	t.Helper()
	select {
	case sealed := <-s:
		raw, err := sealed.AsJSON()
		require.NoError(t, err)
		var event models.EventJson
		require.NoError(t, json.Unmarshal(raw, &event))
		return event
	case <-time.After(time.Second):
		require.Fail(t, "no event was sent")
		return models.EventJson{}
	}
}

func TestEventProducer_SendsWhatTheMiddlewareReports(t *testing.T) {
	issuer, tenant := newIDP(t), uuid.New()
	cfg := fakes.NewConfig("dp", "core", "test-svc", "v0.0.1", uuid.New(), 512)
	cfg.SetIssuer(issuer)
	logger := &fakes.MockLogger{}
	logins, audits, usages := make(sealedSender, 1), make(sealedSender, 1), make(sealedSender, 1)
	on := func(s sealedSender) *adapters.ProducerAdapter {
		return &adapters.ProducerAdapter{Producer: &adapters.EventProducer{Producer: s}}
	}

	authMW, err := middleware.AuthenticationMiddleware(cfg, logger, on(logins), "login")
	require.NoError(t, err)
	e := echo.New()
	e.Use(authMW, middleware.AuditMiddleware(cfg, logger, on(audits), "audit"), middleware.UsageMiddleware(cfg, logger, on(usages), "usage"))
	e.GET("/protected/", func(c echo.Context) error { return c.NoContent(http.StatusOK) })

	require.Equal(t, http.StatusUnauthorized, doGet(t, e, "/protected/", "").Code)
	refused := logins.next(t)
	assert.Equal(t, "login.failure", refused.EventType)
	assert.Equal(t, uuid.Nil, refused.TenantId, "a refused caller has proved no tenant")

	require.Equal(t, http.StatusOK, doGet(t, e, "/protected/", mintToken(t, issuer, tokenOpts{rsc: tenant.String() + ":Acme"})).Code)
	for eventType, sent := range map[string]sealedSender{"login.success": logins, "audit.log": audits, "usage.report": usages} {
		event := sent.next(t)
		assert.Equal(t, eventType, event.EventType)
		assert.Equal(t, tenant, event.TenantId)
		assert.Equal(t, "dp.core.test-svc.v0", event.CreatedBy)
	}
}

// A caller must not keep its requests off the record by naming them zero.
func TestRequestContext_AZeroIDIsReplaced(t *testing.T) {
	ctx := requestctx.SetSessionID(requestctx.SetRequestID(t.Context(), uuid.Nil.String()), uuid.Nil.String())
	assert.NotEqual(t, uuid.Nil, requestctx.GetOrNewRequestUUID(ctx))
	assert.NotEqual(t, uuid.Nil, requestctx.GetOrNewSessionUUID(ctx))
}

func TestEventProducer_SealsTheWholeEvent(t *testing.T) {
	text := func(s string) *string { return &s }
	event := sdkmodels.EventJson{
		Id: uuid.New(), RequestId: uuid.New(), SessionId: uuid.New(), TenantId: uuid.New(),
		EventType: "t", EventSource: "s", CreatedBy: "c", Timestamp: time.Now().UTC(),
		Md5Hash: "d41d8cd98f00b204e9800998ecf8427e", Metadata: map[string]string{"m": "1"}, Tags: &map[string]string{"t": "1"},
		Payload: map[string]any{"p": 1}, Context: map[string]any{"c": 1},
		Message: text("message"), OwnerId: text("owner"), AffectedEntityUri: text("urn:affected"),
		EventSourceUri: text("urn:source"), PayloadUri: text("urn:payload"), ContextUri: text("urn:context"),
	}
	sent := make(sealedSender, 1)
	producer := &adapters.EventProducer{Producer: sent}
	require.NoError(t, producer.Send(t.Context(), "topic", event))

	want, err := json.Marshal(event)
	require.NoError(t, err)
	got, err := (<-sent).AsJSON()
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
}

func TestEventProducer_Send(t *testing.T) {
	sent := make(sealedSender, 1)
	producer := &adapters.EventProducer{Producer: sent}

	sealed, err := models.NewEventBuilder("t", "s", "c", uuid.New(), uuid.New(), uuid.New(), map[string]string{}, "").Build()
	require.NoError(t, err)
	require.NoError(t, producer.Send(t.Context(), "topic", sealed))
	assert.Same(t, sealed, <-sent)

	assert.ErrorContains(t, producer.Send(t.Context(), "topic", sdkmodels.EventJson{}), "event_type cannot be empty")
	assert.ErrorContains(t, producer.Send(t.Context(), "topic", "text"), "string is not an event")
}
