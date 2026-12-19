package tripcommands

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type Point struct {
	Latitude  *float64 `json:"latitude"`
	Longitude *float64 `json:"longitude"`
}
type Command struct {
	CommandID  uuid.UUID `json:"command_id"`
	UserID     uuid.UUID `json:"user_id"`
	DriverID   uuid.UUID `json:"driver_id"`
	StartPoint *Point    `json:"start_point"`
	EndPoint   *Point    `json:"end_point"`
	Price      *int64    `json:"price"`
	IssuedAt   time.Time `json:"issued_at"`
}

func decode(record message.Record) (uuid.UUID, trip.CreateParams, error) {
	var command Command
	if err := json.Unmarshal(record.Value, &command); err != nil {
		return uuid.Nil, trip.CreateParams{}, fmt.Errorf("invalid command JSON: %w", err)
	}
	if command.CommandID == uuid.Nil || command.IssuedAt.IsZero() || command.StartPoint == nil || command.EndPoint == nil || command.Price == nil ||
		command.StartPoint.Latitude == nil || command.StartPoint.Longitude == nil || command.EndPoint.Latitude == nil || command.EndPoint.Longitude == nil {
		return uuid.Nil, trip.CreateParams{}, fmt.Errorf("missing required command field")
	}
	if string(record.Key) != command.DriverID.String() {
		return uuid.Nil, trip.CreateParams{}, fmt.Errorf("command key must equal driver_id")
	}
	params := trip.CreateParams{
		UserID: command.UserID, DriverID: command.DriverID, StartLatitude: *command.StartPoint.Latitude, StartLongitude: *command.StartPoint.Longitude,
		EndLatitude: *command.EndPoint.Latitude, EndLongitude: *command.EndPoint.Longitude, Price: *command.Price,
	}
	if err := params.Validate(); err != nil {
		return uuid.Nil, trip.CreateParams{}, err
	}
	return command.CommandID, params, nil
}

func (c *Consumer) Handle(ctx context.Context, record message.Record) error {
	processingCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	id, params, err := decode(record)
	reason := "validation"
	duplicate := false
	if err == nil {
		duplicate, err = c.creator.Execute(processingCtx, id, params)
		reason = "processing"
	}
	result := "ok"
	if duplicate {
		result = "duplicate"
	}
	if err != nil {
		if dlqErr := c.deadLetter(ctx, record, reason, err); dlqErr != nil {
			return fmt.Errorf("publish DLQ: %w", dlqErr)
		}
		c.logger.ErrorContext(ctx, "command sent to DLQ", "topic", record.Topic, "partition", record.Partition, "offset", record.Offset, "error", err)
		result = "dlq"
	}
	commitCtx, cancelCommit := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancelCommit()
	if err := c.broker.Commit(commitCtx, record); err != nil {
		return fmt.Errorf("commit command offset: %w", err)
	}
	c.consumed.Add(ctx, 1, c.resultAttributes(result))
	return nil
}
