//go:build integration

package trip_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric/noop"

	"github.com/SPROG666/go-autumn-2026/internal/config"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/infra/kafka"
	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
	"github.com/SPROG666/go-autumn-2026/internal/infra/runtime"
	"github.com/SPROG666/go-autumn-2026/internal/infra/telemetry"
	"github.com/SPROG666/go-autumn-2026/internal/message"
	"github.com/SPROG666/go-autumn-2026/internal/repository/outbox"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/finish"
	outboxworker "github.com/SPROG666/go-autumn-2026/internal/worker/outbox"
)

type testPublisher struct {
	available atomic.Bool
	sent      atomic.Int64
	broker    *kafka.Client
	started   chan struct{}
	release   chan struct{}
	startOnce sync.Once
	calls     atomic.Int64
}

func (p *testPublisher) Publish(ctx context.Context, record message.Record) error {
	if !p.available.Load() {
		return errors.New("broker unavailable")
	}
	p.calls.Add(1)
	if p.started != nil {
		p.startOnce.Do(func() { close(p.started) })
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := p.broker.Publish(ctx, record); err != nil {
		return err
	}
	p.sent.Add(1)
	return nil
}

func TestTwoOutboxWorkersDoNotPublishLockedEventTwice(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	store := outbox.New(f.pool)
	value := newTrip()
	if err := value.Finish(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(ctx, func(ctx context.Context) error { return store.Save(ctx, value) }); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	client, err := kafka.New(kafka.Config{Brokers: cfg.BrokerBrokers, Topic: cfg.TripCommandsTopic, Group: "outbox-concurrency-test", Timeout: 3 * time.Second, BatchSize: 1}, noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	broker := &testPublisher{broker: client, started: make(chan struct{}), release: make(chan struct{})}
	broker.available.Store(true)
	release := sync.OnceFunc(func() { close(broker.release) })
	t.Cleanup(release)
	retry := resilience.Retry{Backoff: resilience.Backoff{Initial: time.Millisecond, Max: time.Millisecond, Multiplier: 2}, Attempts: 1}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	for range 2 {
		worker, err := outboxworker.New(store, f.tx, broker, cfg.TripEventsTopic, 10*time.Millisecond, 3*time.Second, 5, retry, logger, noop.NewMeterProvider().Meter("test"))
		if err != nil {
			t.Fatal(err)
		}
		worker.Start(ctx)
		t.Cleanup(func() {
			release()
			if err := worker.Stop(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	select {
	case <-broker.started:
	case <-time.After(5 * time.Second):
		t.Fatal("publisher did not start")
	}
	time.Sleep(200 * time.Millisecond)
	if calls := broker.calls.Load(); calls != 1 {
		t.Fatalf("concurrent publish calls: %d", calls)
	}
	release()
	deadline := time.Now().Add(5 * time.Second)
	for broker.sent.Load() != 1 {
		if time.Now().After(deadline) {
			t.Fatal("event not sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOutboxRetriesAfterBrokerRecovery(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	store := outbox.New(f.pool)
	value := newTrip()
	if err := value.Finish(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(ctx, func(ctx context.Context) error { return store.Save(ctx, value) }); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	client, err := kafka.New(kafka.Config{Brokers: cfg.BrokerBrokers, Topic: cfg.TripCommandsTopic, Group: "outbox-test", Timeout: 3 * time.Second, BatchSize: 1}, noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	broker := &testPublisher{broker: client}
	retry := resilience.Retry{Backoff: resilience.Backoff{Initial: time.Millisecond, Max: time.Millisecond, Multiplier: 2}, Attempts: 1}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	worker, err := outboxworker.New(store, f.tx, broker, cfg.TripEventsTopic, 10*time.Millisecond, 3*time.Second, 5, retry, logger, noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	worker.Start(ctx)
	t.Cleanup(func() {
		if err := worker.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		var attempts int
		var published bool
		if err := f.pool.QueryRow(ctx, `SELECT attempts, published_at IS NOT NULL FROM outbox_events WHERE aggregate_id=$1`, value.ID).Scan(&attempts, &published); err != nil {
			t.Fatal(err)
		}
		if attempts > 0 {
			if published {
				t.Fatal("failed event marked published")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failure not recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
	broker.available.Store(true)
	for {
		var published bool
		if err := f.pool.QueryRow(ctx, `SELECT published_at IS NOT NULL FROM outbox_events WHERE aggregate_id=$1`, value.ID).Scan(&published); err != nil {
			t.Fatal(err)
		}
		if published {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("event not published after recovery")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if broker.sent.Load() != 1 {
		t.Fatal(broker.sent.Load())
	}
}

func TestFinishAndOutboxAreAtomic(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	observer, err := telemetry.NewTripObserver(slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	usecase := finish.New(f.repo, f.history, f.tx, runtime.Clock{}, observer).WithOutbox(outbox.New(f.pool))
	first := newTrip()
	if _, err := f.repo.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := usecase.Execute(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	var status string
	var count int
	if err := f.pool.QueryRow(ctx, `SELECT status, (SELECT count(*) FROM outbox_events WHERE aggregate_id=$1) FROM trips WHERE id=$1`, first.ID).Scan(&status, &count); err != nil || status != trip.StatusCompleted || count != 1 {
		t.Fatal(status, count, err)
	}
	second := newTrip()
	if _, err := f.repo.Create(ctx, second); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `CREATE FUNCTION reject_outbox() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'outbox unavailable'; END $$; CREATE TRIGGER reject_outbox BEFORE INSERT ON outbox_events FOR EACH ROW EXECUTE FUNCTION reject_outbox()`); err != nil {
		t.Fatal(err)
	}
	if _, err := usecase.Execute(ctx, second.ID); err == nil {
		t.Fatal("expected outbox failure")
	}
	if err := f.pool.QueryRow(ctx, `SELECT status, (SELECT count(*) FROM outbox_events WHERE aggregate_id=$1) FROM trips WHERE id=$1`, second.ID).Scan(&status, &count); err != nil || status != trip.StatusActive || count != 0 {
		t.Fatal(status, count, err)
	}
}

func TestOutboxSkipsLockedAndPreservesAggregateOrder(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	value := newTrip()
	if err := value.Finish(time.Now()); err != nil {
		t.Fatal(err)
	}
	store := outbox.New(f.pool)
	if err := f.tx.Do(ctx, func(ctx context.Context) error { return store.Save(ctx, value) }); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(ctx, func(ctx context.Context) error { return store.Save(ctx, value) }); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(ctx, func(ctx context.Context) error {
		first, err := store.LockBatch(ctx, 10)
		if err != nil || len(first) != 1 {
			t.Fatalf("first batch: %v %v", first, err)
		}
		otherTx := f.tx
		if err := otherTx.Do(context.Background(), func(other context.Context) error {
			second, err := store.LockBatch(other, 10)
			if err != nil || len(second) != 0 {
				t.Fatalf("locked batch: %v %v", second, err)
			}
			return nil
		}); err != nil {
			return err
		}
		return store.Published(ctx, first[0].ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(ctx, func(ctx context.Context) error {
		next, err := store.LockBatch(ctx, 10)
		if err != nil || len(next) != 1 {
			t.Fatalf("next batch: %v %v", next, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
