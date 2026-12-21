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
	broker *kafka.Client
	before func(context.Context) error
	calls  atomic.Int64
	sent   atomic.Int64
}

func (p *testPublisher) Publish(ctx context.Context, record message.Record) error {
	p.calls.Add(1)
	if p.before != nil {
		if err := p.before(ctx); err != nil {
			return err
		}
	}
	if err := p.broker.Publish(ctx, record); err != nil {
		return err
	}
	p.sent.Add(1)
	return nil
}

func newOutboxWorkers(t *testing.T, f *databaseFixture) (*testPublisher, *outboxworker.Worker, *outboxworker.Worker) {
	t.Helper()
	store := outbox.New(f.pool, 5*time.Second)
	value := newTrip()
	if err := value.Finish(time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.tx.Do(t.Context(), func(ctx context.Context) error { return store.Save(ctx, value) }); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	meter := noop.NewMeterProvider().Meter("test")
	client, err := kafka.New(kafka.Config{Brokers: cfg.BrokerBrokers, Topic: cfg.TripCommandsTopic, Group: "outbox-test", Timeout: 3 * time.Second, BatchSize: 1}, meter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	broker := &testPublisher{broker: client}
	retry := resilience.Retry{Backoff: resilience.Backoff{Initial: time.Hour, Max: time.Hour, Multiplier: 2}, Attempts: 1}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	newWorker := func() *outboxworker.Worker {
		worker, err := outboxworker.New(store, f.tx, broker, cfg.TripEventsTopic, cfg.OutboxPollInterval, 3*time.Second, 5, retry, logger, meter)
		if err != nil {
			t.Fatal(err)
		}
		return worker
	}
	return broker, newWorker(), newWorker()
}

func TestTwoOutboxWorkersDoNotPublishLockedEventTwice(t *testing.T) {
	f := database(t)
	broker, first, second := newOutboxWorkers(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	broker.before = func(ctx context.Context) error {
		if broker.calls.Load() != 1 {
			return errors.New("second worker tried to publish the locked event")
		}
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	var wg sync.WaitGroup
	var firstErr error
	wg.Go(func() { firstErr = first.ProcessBatch(ctx) })
	defer wg.Wait()
	defer unblock()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// The first transaction holds the row lock until the second poll has finished.
	if err := second.ProcessBatch(ctx); err != nil {
		t.Fatal(err)
	}
	if calls := broker.calls.Load(); calls != 1 {
		t.Fatalf("concurrent publish calls: %d", calls)
	}
	unblock()
	wg.Wait()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	if err := second.ProcessBatch(ctx); err != nil {
		t.Fatal(err)
	}
	if broker.calls.Load() != 1 || broker.sent.Load() != 1 {
		t.Fatalf("calls=%d sent=%d", broker.calls.Load(), broker.sent.Load())
	}
}

func TestOutboxRetriesAfterBrokerRecovery(t *testing.T) {
	f := database(t)
	broker, worker, _ := newOutboxWorkers(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var failedAt time.Time
	broker.before = func(ctx context.Context) error {
		// Sample the database clock after the batch transaction has started.
		if err := f.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&failedAt); err != nil {
			return err
		}
		return errors.New("broker unavailable")
	}
	if err := worker.ProcessBatch(ctx); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var published bool
	var lastError string
	var next time.Time
	if err := f.pool.QueryRow(ctx, `SELECT attempts, published_at IS NOT NULL, last_error, next_attempt_at FROM outbox_events`).Scan(&attempts, &published, &lastError, &next); err != nil {
		t.Fatal(err)
	}
	if published || attempts != 1 || lastError != "broker unavailable" || next.Before(failedAt.Add(time.Hour)) {
		t.Fatalf("published=%v attempts=%d last_error=%q retry delay=%s", published, attempts, lastError, next.Sub(failedAt))
	}
	broker.before = nil
	if err := worker.ProcessBatch(ctx); err != nil {
		t.Fatal(err)
	}
	if broker.calls.Load() != 1 {
		t.Fatal("retried before next_attempt_at")
	}
	// Make the pending event due in this test's private schema without sleeping.
	if _, err := f.pool.Exec(ctx, `UPDATE outbox_events SET next_attempt_at=clock_timestamp() WHERE published_at IS NULL`); err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessBatch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT published_at IS NOT NULL AND last_error IS NULL FROM outbox_events`).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if !published || broker.calls.Load() != 2 || broker.sent.Load() != 1 {
		t.Fatalf("published=%v calls=%d sent=%d", published, broker.calls.Load(), broker.sent.Load())
	}
}

func TestOutboxStatsRespectsQueryTimeout(t *testing.T) {
	f := database(t)
	// An already exhausted query budget must fail even with a live parent.
	store := outbox.New(f.pool, 0)
	if _, _, err := store.Stats(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stats with exhausted budget: %v", err)
	}
	store = outbox.New(f.pool, 5*time.Second)
	if count, age, err := store.Stats(t.Context()); err != nil || count != 0 || age != 0 {
		t.Fatalf("empty outbox: count=%d age=%f err=%v", count, age, err)
	}
}

func TestFinishAndOutboxAreAtomic(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	observer, err := telemetry.NewTripObserver(slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	usecase := finish.New(f.repo, f.history, f.tx, runtime.Clock{}, observer).WithOutbox(outbox.New(f.pool, 5*time.Second))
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
	store := outbox.New(f.pool, 5*time.Second)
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
