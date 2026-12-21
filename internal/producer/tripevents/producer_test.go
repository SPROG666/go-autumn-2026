package tripevents_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
	"github.com/SPROG666/go-autumn-2026/internal/producer/tripevents"
)

func TestCompletedEventAndFailureMetric(t *testing.T) {
	for _, failure := range []bool{false, true} {
		t.Run(map[bool]string{false: "ok", true: "publish failure"}[failure], func(t *testing.T) {
			ctx := context.Background()
			writer := NewMockwriter(gomock.NewController(t))
			reader := sdkmetric.NewManualReader()
			provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
			t.Cleanup(func() {
				if err := provider.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})
			producer, err := tripevents.New(writer, "events", time.Second, slog.New(slog.NewJSONHandler(io.Discard, nil)), provider.Meter("test"))
			if err != nil {
				t.Fatal(err)
			}
			at := time.Unix(100, 0).UTC()
			value := trip.Trip{ID: uuid.New(), UserID: uuid.New(), DriverID: uuid.New(), Price: 10, StartedAt: at.Add(-time.Minute), FinishedAt: &at}
			writer.EXPECT().Publish(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, record message.Record) error {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("missing publish deadline")
				}
				checkEvent(t, record, value)
				if failure {
					return errors.New("broker unavailable")
				}
				return nil
			})
			err = producer.Completed(ctx, value)
			if (err != nil) != failure {
				t.Fatal(err)
			}
			var data metricdata.ResourceMetrics
			if err := reader.Collect(ctx, &data); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, scope := range data.ScopeMetrics {
				for _, measurement := range scope.Metrics {
					if measurement.Name == "tripgo.events.published" {
						points := measurement.Data.(metricdata.Sum[int64]).DataPoints
						if len(points) != 1 || points[0].Value != 1 {
							t.Fatal(points)
						}
						result, ok := points[0].Attributes.Value("result")
						want := "ok"
						if failure {
							want = "error"
						}
						if !ok || result.AsString() != want {
							t.Fatal(result)
						}
						found = true
					}
				}
			}
			if !found {
				t.Fatal("missing publication metric")
			}
		})
	}
}

func checkEvent(t *testing.T, record message.Record, value trip.Trip) {
	t.Helper()
	var event tripevents.CompletedEvent
	if err := json.Unmarshal(record.Value, &event); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{}
	for _, header := range record.Headers {
		headers[header.Key] = string(header.Value)
	}
	if record.Topic != "events" || string(record.Key) != value.ID.String() || event.TripID != value.ID || event.UserID != value.UserID || event.DriverID != value.DriverID || event.Price != value.Price || !event.FinishedAt.Equal(*value.FinishedAt) || !event.StartedAt.Equal(value.StartedAt) || event.EventID == uuid.Nil || event.OccurredAt.IsZero() || event.EventType != tripevents.EventType || headers["event_id"] != event.EventID.String() || headers["event_type"] != event.EventType || headers["content-type"] != "application/json" {
		t.Error(record, event, headers)
	}
}
