//go:build integration

package trip_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/SPROG666/go-autumn-2026/internal/gateway/push"
	"github.com/SPROG666/go-autumn-2026/internal/worker/positions"
)

type pollingTicker struct{ ticks chan time.Time }

func (t *pollingTicker) C() <-chan time.Time { return t.ticks }
func (*pollingTicker) Stop()                 {}

type pollingObserver struct {
	checks   chan string
	requests chan string
	active   chan int64
}

func (o *pollingObserver) Check(_ context.Context, result string) { o.checks <- result }
func (*pollingObserver) Queue(context.Context, int64)             {}
func (o *pollingObserver) Active(_ context.Context, count int64)  { o.active <- count }
func (o *pollingObserver) Requested(_ context.Context, result string, _ time.Duration) {
	o.requests <- result
}
func (o *pollingObserver) Cancelled(context.Context) { o.requests <- "cancelled" }

type pollingScans struct{ done chan struct{} }

func (*pollingScans) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (s *pollingScans) OnEnd(span sdktrace.ReadOnlySpan) {
	if span.Name() == "positions.scan" {
		s.done <- struct{}{}
	}
}
func (*pollingScans) Shutdown(context.Context) error   { return nil }
func (*pollingScans) ForceFlush(context.Context) error { return nil }

func awaitPolling[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("polling synchronization timed out")
		var zero T
		return zero
	}
}

func TestPollingCursorDoesNotStarveTripsWhenQueueOverflows(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
		result string
	}{
		{name: "accepted", status: http.StatusAccepted, result: "success"},
		{name: "failed", status: http.StatusServiceUnavailable, result: "error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := database(t)
			ctx := context.Background()
			const tripCount = 12
			startedAt := time.Now().UTC().Add(-time.Hour)
			drivers := make([]uuid.UUID, 0, tripCount)
			for i := range tripCount {
				value := newTrip()
				value.StartedAt = startedAt.Add(time.Duration(i) * time.Second)
				if _, err := f.repo.Create(ctx, value); err != nil {
					t.Fatal(err)
				}
				drivers = append(drivers, value.DriverID)
			}
			var mu sync.Mutex
			calls := make(map[uuid.UUID]int)
			permits := make(chan struct{}, tripCount)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					RecipientID uuid.UUID `json:"recipient_id"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					http.Error(w, "invalid request", http.StatusBadRequest)
					return
				}
				select {
				case <-permits:
				case <-r.Context().Done():
					return
				}
				mu.Lock()
				calls[body.RecipientID]++
				mu.Unlock()
				w.WriteHeader(test.status)
			}))
			t.Cleanup(server.Close)
			gateway, err := push.New(server.URL, 5*time.Second, noop.NewTracerProvider())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gateway.Close)
			scans := &pollingScans{done: make(chan struct{}, 1)}
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(scans))
			t.Cleanup(func() {
				if err := provider.Shutdown(ctx); err != nil {
					t.Error(err)
				}
			})
			ticker := &pollingTicker{ticks: make(chan time.Time)}
			observer := &pollingObserver{checks: make(chan string, 32), requests: make(chan string, 32), active: make(chan int64, 32)}
			pool := positions.New(positions.Config{Workers: 2, QueueSize: 4, StaleAfter: time.Minute, RequestTimeout: 5 * time.Second},
				f.repo, gateway, ticker, observer, slog.New(slog.NewJSONHandler(io.Discard, nil)), provider.Tracer("test"))
			pool.Start(ctx)
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				if err := pool.Stop(cleanup); err != nil {
					t.Error(err)
				}
			})
			awaitPolling(t, observer.active)
			total := 0
			for tick := range 4 {
				ticker.ticks <- time.Now()
				awaitPolling(t, scans.done)
				queued, dropped := 0, 0
				for len(observer.checks) > 0 {
					switch result := <-observer.checks; result {
					case "queued":
						queued++
					case "dropped":
						dropped++
					default:
						t.Fatal("unexpected scan result", result)
					}
				}
				if queued == 0 || dropped > 1 || tick == 0 && dropped != 1 {
					t.Fatalf("tick %d: queued=%d dropped=%d", tick, queued, dropped)
				}
				for range queued {
					permits <- struct{}{}
				}
				for range queued {
					if got := awaitPolling(t, observer.requests); got != test.result {
						t.Fatalf("request=%s want=%s", got, test.result)
					}
				}
				for range 2 * queued {
					awaitPolling(t, observer.active)
				}
				total += queued
				mu.Lock()
				unique := len(calls)
				mu.Unlock()
				if unique != min(total, tripCount) {
					t.Fatalf("tick %d: %d attempts reached only %d drivers", tick, total, unique)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			for _, driver := range drivers {
				if calls[driver] == 0 {
					t.Fatal("driver never polled", driver)
				}
			}
			t.Logf("four ticks: %d attempts, all %d drivers polled", total, len(drivers))
		})
	}
}
