package adapters

import (
	"context"
	"fmt"

	sdkmodels "github.com/grasp-labs/ds-event-stream-go-sdk/models"
	"github.com/grasp-labs/ds-event-stream-go-sdk/v2/dskafka"
	"github.com/grasp-labs/ds-event-stream-go-sdk/v2/models"
)

// EventProducer implements interfaces.Producer with the v2 Kafka producer. It
// sends a *models.SealedEvent, and seals the v1 events this module makes.
type EventProducer struct {
	// Producer is a v2 *dskafka.Producer.
	Producer interface {
		SendEvent(ctx context.Context, topic string, event *models.SealedEvent, headers ...dskafka.Header) error
		Close() error
	}
}

func (p *EventProducer) Send(ctx context.Context, topic string, value any) error {
	switch event := value.(type) {
	case *models.SealedEvent:
		return p.Producer.SendEvent(ctx, topic, event)
	case sdkmodels.EventJson:
		sealed, err := seal(event)
		if err != nil {
			return fmt.Errorf("EventProducer: %w", err)
		}
		return p.Producer.SendEvent(ctx, topic, sealed)
	default:
		return fmt.Errorf("EventProducer: %T is not an event", value)
	}
}

func (p *EventProducer) Close() error {
	return p.Producer.Close()
}

// seal is the same event in v2.
func seal(event sdkmodels.EventJson) (*models.SealedEvent, error) {
	b := models.NewEventBuilder(event.EventType, event.EventSource, event.CreatedBy,
		event.TenantId, event.SessionId, event.RequestId, event.Metadata, event.Md5Hash).
		WithId(event.Id).
		WithTimestamp(event.Timestamp).
		WithPayload(event.Payload).
		WithContext(event.Context)
	if event.Tags != nil {
		b.WithTags(*event.Tags)
	}
	for _, field := range []struct {
		value *string
		set   func(string) *models.EventBuilder
	}{
		{event.Message, b.WithMessage},
		{event.OwnerId, b.WithOwnerId},
		{event.AffectedEntityUri, b.WithAffectedEntityUri},
		{event.EventSourceUri, b.WithEventSourceUri},
		{event.PayloadUri, b.WithPayloadUri},
		{event.ContextUri, b.WithContextUri},
	} {
		if field.value != nil {
			field.set(*field.value)
		}
	}
	return b.Build()
}
