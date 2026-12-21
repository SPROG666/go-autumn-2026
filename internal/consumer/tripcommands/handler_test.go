package tripcommands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/consumer/tripcommands"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

const (
	duplicateResult = "duplicate"
	dlqTopic        = "dlq"
	businessFailure = "business failure"
)

func validRecord(t *testing.T) message.Record {
	t.Helper()
	driver := uuid.New()
	payload := map[string]any{"command_id": uuid.New(), "user_id": uuid.New(), "driver_id": driver, "start_point": map[string]any{"latitude": 0, "longitude": 0}, "end_point": map[string]any{"latitude": 1, "longitude": 2}, "price": 10, "issued_at": "2026-01-01T00:00:00Z", "future_field": "ignored"}
	value, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return message.Record{Topic: "commands", Partition: 2, Offset: 10, Key: []byte(driver.String()), Value: value, Headers: []message.Header{{Key: "content-type", Value: []byte("application/json")}}}
}

func TestCommandOutcomes(t *testing.T) {
	for _, name := range []string{"ok", duplicateResult, "malformed", businessFailure, "missing field", "wrong key"} {
		t.Run(name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			broker := NewMockbroker(ctrl)
			creator := NewMockcreator(ctrl)
			consumer, err := tripcommands.New(tripcommands.Config{DLQTopic: dlqTopic, Workers: 2, Timeout: time.Second}, broker, creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
			if err != nil {
				t.Fatal(err)
			}
			record := validRecord(t)
			switch name {
			case "malformed":
				record.Value = []byte("broken")
			case "missing field":
				record.Value = []byte(`{"command_id":"11111111-1111-1111-1111-111111111111"}`)
			case "wrong key":
				record.Key = []byte("wrong")
			}
			dlq := name != "ok" && name != duplicateResult
			var processed *gomock.Call
			if name == "ok" || name == duplicateResult || name == businessFailure {
				var failure error
				if name == "business failure" {
					failure = errors.New("driver busy")
				}
				processed = creator.EXPECT().Execute(gomock.Any(), gomock.Any(), gomock.Any()).Return(name == duplicateResult, failure)
			}
			if dlq {
				sent := broker.EXPECT().Publish(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, got message.Record) error {
					headers := map[string]string{}
					for _, header := range got.Headers {
						headers[header.Key] = string(header.Value)
					}
					if got.Topic != dlqTopic || !bytes.Equal(got.Value, record.Value) || !bytes.Equal(got.Key, record.Key) {
						t.Error("DLQ changed original record")
					}
					for _, key := range []string{"dlq.reason", "dlq.error", "dlq.original_topic", "dlq.original_partition", "dlq.original_offset", "dlq.occurred_at"} {
						if headers[key] == "" {
							t.Error("missing header", key)
						}
					}
					if headers["dlq.original_topic"] != "commands" || headers["dlq.original_partition"] != "2" || headers["dlq.original_offset"] != "10" {
						t.Error(headers)
					}
					if _, err := time.Parse(time.RFC3339Nano, headers["dlq.occurred_at"]); err != nil {
						t.Error(err)
					}
					return nil
				})
				if processed != nil {
					sent.After(processed)
				}
				processed = sent
			}
			committed := broker.EXPECT().Commit(gomock.Any(), record).Return(nil)
			if processed != nil {
				committed.After(processed)
			}
			if err := consumer.Handle(context.Background(), record); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDLQFailureDoesNotCommit(t *testing.T) {
	ctrl := gomock.NewController(t)
	broker := NewMockbroker(ctrl)
	creator := NewMockcreator(ctrl)
	consumer, err := tripcommands.New(tripcommands.Config{DLQTopic: dlqTopic, Workers: 1, Timeout: time.Second}, broker, creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	record := validRecord(t)
	record.Value = []byte("bad JSON")
	failure := errors.New("DLQ unavailable")
	broker.EXPECT().Publish(gomock.Any(), gomock.Any()).Return(failure)
	if err := consumer.Handle(context.Background(), record); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestProcessingDeadlineStillAllowsDLQAndCommit(t *testing.T) {
	ctrl := gomock.NewController(t)
	broker := NewMockbroker(ctrl)
	creator := NewMockcreator(ctrl)
	consumer, err := tripcommands.New(tripcommands.Config{DLQTopic: dlqTopic, Workers: 1, Timeout: time.Millisecond}, broker, creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	record := validRecord(t)
	creator.EXPECT().Execute(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ uuid.UUID, _ any) (bool, error) { <-ctx.Done(); return false, ctx.Err() })
	broker.EXPECT().Publish(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, _ message.Record) error { return ctx.Err() })
	broker.EXPECT().Commit(gomock.Any(), record).DoAndReturn(func(ctx context.Context, _ message.Record) error { return ctx.Err() })
	if err := consumer.Handle(context.Background(), record); err != nil {
		t.Fatal(err)
	}
}
