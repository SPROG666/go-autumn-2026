package tripevents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

const EventType = "trip.completed"

type CompletedEvent struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  string    `json:"event_type"`
	TripID     uuid.UUID `json:"trip_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	Price      int64     `json:"price"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	OccurredAt time.Time `json:"occurred_at"`
}

type Producer struct {
	writer    writer
	topic     string
	timeout   time.Duration
	logger    *slog.Logger
	published metric.Int64Counter
}

func New(writer writer, topic string, timeout time.Duration, logger *slog.Logger, meter metric.Meter) (*Producer, error) {
	counter, err := meter.Int64Counter("tripgo.events.published")
	if err != nil {
		return nil, fmt.Errorf("event published metric: %w", err)
	}
	return &Producer{writer: writer, topic: topic, timeout: timeout, logger: logger, published: counter}, nil
}

func (p *Producer) Completed(ctx context.Context, value trip.Trip) (err error) {
	// Publication has its own bounded lifetime after the DB commit.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.timeout)
	defer cancel()
	defer func() {
		result := "ok"
		if err != nil {
			result = "error"
			p.logger.ErrorContext(ctx, "trip completed event lost", "trip_id", value.ID, "error", err)
		}
		p.published.Add(ctx, 1, metric.WithAttributes(attribute.String("event_type", EventType), attribute.String("result", result)))
	}()
	id, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("generate event ID: %w", err)
	}
	if value.FinishedAt == nil {
		return fmt.Errorf("completed trip has no finished_at")
	}
	body, err := json.Marshal(CompletedEvent{
		EventID: id, EventType: EventType, TripID: value.ID, UserID: value.UserID, DriverID: value.DriverID, Price: value.Price,
		StartedAt: value.StartedAt.UTC(), FinishedAt: value.FinishedAt.UTC(), OccurredAt: time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("encode completed event: %w", err)
	}
	err = p.writer.Publish(ctx, message.Record{Topic: p.topic, Key: []byte(value.ID.String()), Value: body, Headers: []message.Header{
		{Key: "event_type", Value: []byte(EventType)}, {Key: "event_id", Value: []byte(id.String())}, {Key: "content-type", Value: []byte("application/json")},
	}})
	if err != nil {
		return fmt.Errorf("publish completed event: %w", err)
	}
	return nil
}
