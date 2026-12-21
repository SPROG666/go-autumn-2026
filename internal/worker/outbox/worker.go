package outbox

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
	"github.com/SPROG666/go-autumn-2026/internal/message"
	repository "github.com/SPROG666/go-autumn-2026/internal/repository/outbox"
)

type Worker struct {
	store *repository.Repository
	tx    interface {
		Do(context.Context, func(context.Context) error) error
	}
	broker interface {
		Publish(context.Context, message.Record) error
	}
	topic             string
	interval, timeout time.Duration
	batch             int
	retry             resilience.Retry
	logger            *slog.Logger
	pending           metric.Int64Gauge
	published         metric.Int64Counter
	eventsPublished   metric.Int64Counter
	age               metric.Float64Histogram
	stop              context.CancelFunc
	done              chan struct{}
}

func New(store *repository.Repository, tx interface {
	Do(context.Context, func(context.Context) error) error
}, broker interface {
	Publish(context.Context, message.Record) error
}, topic string, interval, timeout time.Duration, batch int, retry resilience.Retry, logger *slog.Logger, meter metric.Meter,
) (*Worker, error) {
	pending, err := meter.Int64Gauge("tripgo.outbox.pending")
	if err != nil {
		return nil, err
	}
	published, err := meter.Int64Counter("tripgo.outbox.published")
	if err != nil {
		return nil, err
	}
	eventsPublished, err := meter.Int64Counter("tripgo.events.published")
	if err != nil {
		return nil, err
	}
	age, err := meter.Float64Histogram("tripgo.outbox.age", metric.WithUnit("s"))
	if err != nil {
		return nil, err
	}
	return &Worker{store: store, tx: tx, broker: broker, topic: topic, interval: interval, timeout: timeout, batch: batch, retry: retry, logger: logger, pending: pending, published: published, eventsPublished: eventsPublished, age: age, done: make(chan struct{})}, nil
}

func (w *Worker) Start(ctx context.Context) {
	ctx, w.stop = context.WithCancel(ctx)
	go func() {
		defer close(w.done)
		w.logger.InfoContext(ctx, "outbox publisher started")
		defer w.logger.Info("outbox publisher stopped")
		ticker := time.NewTicker(w.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := w.ProcessBatch(ctx); err != nil && ctx.Err() == nil {
					w.logger.WarnContext(ctx, "outbox publisher failed", "error", err)
				}
			}
		}
	}()
}

func (w *Worker) Stop(ctx context.Context) error {
	if w.stop == nil {
		return nil
	}
	w.stop()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ProcessBatch runs one poll cycle and returns after the transaction completes.
func (w *Worker) ProcessBatch(ctx context.Context) error {
	count, age, err := w.store.Stats(ctx)
	if err != nil {
		return err
	}
	w.pending.Record(ctx, count)
	if count > 0 {
		w.age.Record(ctx, age)
	}
	return w.tx.Do(ctx, func(ctx context.Context) error {
		events, err := w.store.LockBatch(ctx, w.batch)
		if err != nil {
			return err
		}
		for _, event := range events {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := w.publish(ctx, event); err != nil {
				return err
			}
		}
		return nil
	})
}

func (w *Worker) publish(ctx context.Context, event repository.Event) error {
	callCtx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	record := message.Record{Topic: w.topic, Key: []byte(event.TripID.String()), Value: event.Payload, Headers: []message.Header{{Key: "event_type", Value: []byte(event.Type)}, {Key: "event_id", Value: []byte(event.ID.String())}, {Key: "content-type", Value: []byte("application/json")}}}
	err := w.broker.Publish(callCtx, record)
	result := "ok"
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		result = "error"
		w.logger.WarnContext(ctx, "outbox publish failed", "event_id", event.ID, "error", err)
		// Jitter spreads retries; it is not used for cryptography.
		if updateErr := w.store.Failed(ctx, event.ID, err, w.retry.Backoff.Delay(event.Attempts, rand.Float64())); updateErr != nil { // #nosec G404
			return updateErr
		}
	} else if err := w.store.Published(ctx, event.ID); err != nil {
		return err
	}
	w.published.Add(ctx, 1, metric.WithAttributes(attribute.String("result", result)))
	w.eventsPublished.Add(ctx, 1, metric.WithAttributes(attribute.String("event_type", event.Type), attribute.String("result", result)))
	return nil
}
