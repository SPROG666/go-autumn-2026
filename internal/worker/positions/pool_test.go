package positions_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/gateway/push"
	"github.com/SPROG666/go-autumn-2026/internal/worker/positions"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

const (
	resultSuccess           = "success"
	resultError             = "error"
	resultCancelledInFlight = "cancelled_in_flight"
)

type manualTicker struct {
	ticks   chan time.Time
	stopped chan struct{}
}

func (t *manualTicker) C() <-chan time.Time { return t.ticks }
func (t *manualTicker) Stop()               { close(t.stopped) }

type fixture struct {
	pool     *positions.Pool
	repo     *MocktripRepository
	push     *Mockgateway
	observer *Mockobserver
	ticker   *manualTicker
	checks   chan string
	requests chan string
}

func newFixture(t *testing.T, workers, size int) *fixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &fixture{
		repo: NewMocktripRepository(ctrl), push: NewMockgateway(ctrl), observer: NewMockobserver(ctrl),
		ticker: &manualTicker{ticks: make(chan time.Time), stopped: make(chan struct{})}, checks: make(chan string, 100), requests: make(chan string, 100),
	}
	f.observer.EXPECT().Queue(gomock.Any(), gomock.Any()).AnyTimes()
	f.observer.EXPECT().Active(gomock.Any(), gomock.Any()).AnyTimes()
	f.observer.EXPECT().Check(gomock.Any(), gomock.Any()).Do(func(_ context.Context, result string) { f.checks <- result }).AnyTimes()
	f.observer.EXPECT().Requested(gomock.Any(), gomock.Any(), gomock.Any()).Do(func(_ context.Context, result string, _ time.Duration) { f.requests <- result }).AnyTimes()
	f.observer.EXPECT().Cancelled(gomock.Any()).Do(func(context.Context) { f.requests <- "cancelled" }).AnyTimes()
	f.pool = positions.New(positions.Config{Workers: workers, QueueSize: size, StaleAfter: time.Minute, RequestTimeout: time.Minute},
		f.repo, f.push, f.ticker, f.observer, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewTracerProvider().Tracer("test"))
	return f
}

func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("synchronization timed out")
		var zero T
		return zero
	}
}

func stale() position.StaleTrip { return position.StaleTrip{ID: uuid.New(), DriverID: uuid.New()} }
func (f *fixture) tick(t *testing.T, trips []position.StaleTrip, results ...string) {
	t.Helper()
	f.repo.EXPECT().Stale(gomock.Any(), time.Minute).Return(trips, nil)
	f.ticker.ticks <- time.Now()
	for _, want := range results {
		if got := receive(t, f.checks); got != want {
			t.Fatalf("check=%s want=%s", got, want)
		}
	}
}

func (f *fixture) start(t *testing.T, ctx context.Context) {
	t.Helper()
	f.pool.Start(ctx)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.pool.Stop(cleanup); err != nil {
			t.Error(err)
		}
	})
}

func TestDuplicateCancelAndOverflow(t *testing.T) {
	f := newFixture(t, 1, 1)
	a, b, c := stale(), stale(), stale()
	started, release := make(chan struct{}), make(chan struct{})
	f.push.EXPECT().RequestPosition(gomock.Any(), a).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("missing task deadline")
		}
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	f.start(t, context.Background())
	f.tick(t, []position.StaleTrip{a}, "queued")
	receive(t, started)
	f.tick(t, []position.StaleTrip{a, b, b, c}, "duplicate", "queued", "duplicate", "dropped")
	f.pool.Cancel(b.ID)
	f.pool.Cancel(b.ID)
	f.pool.Cancel(c.ID)
	close(release)
	if got := receive(t, f.requests); got != resultSuccess {
		t.Fatal(got)
	}
	if err := f.pool.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, f.requests); got != "cancelled" {
		t.Fatal(got)
	}
	if len(f.requests) != 0 {
		t.Fatal("overflow or repeated cancellation counted as a request")
	}
	receive(t, f.ticker.stopped)
	// No expectation for b: processing a canceled channel entry must not push.
}

func TestFixedWorkersDrainAndRecoverAfterError(t *testing.T) {
	f := newFixture(t, 2, 10)
	trips := make([]position.StaleTrip, 8)
	results := make([]string, len(trips))
	for i := range trips {
		trips[i], results[i] = stale(), "queued"
	}
	started := make(chan struct{}, len(trips))
	release := make(chan struct{})
	var active, maximum, calls atomic.Int64
	f.push.EXPECT().RequestPosition(gomock.Any(), gomock.Any()).Times(len(trips)).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
		n := active.Add(1)
		defer active.Add(-1)
		for current := maximum.Load(); n > current; current = maximum.Load() {
			if maximum.CompareAndSwap(current, n) {
				break
			}
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		if calls.Add(1) == 1 {
			return errors.New("temporary push failure")
		}
		return nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.start(t, ctx)
	f.tick(t, trips, results...)
	receive(t, started)
	receive(t, started)
	if maximum.Load() != 2 {
		t.Fatal("workers not running concurrently")
	}
	cancel() // stop the scanner, but let accepted jobs finish normally.
	close(release)
	if err := f.pool.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	errorsSeen := 0
	for range trips {
		if receive(t, f.requests) == resultError {
			errorsSeen++
		}
	}
	if calls.Load() != int64(len(trips)) || maximum.Load() != 2 || errorsSeen != 1 {
		t.Fatalf("calls=%d max=%d errors=%d", calls.Load(), maximum.Load(), errorsSeen)
	}
}

func TestShutdownDeadlineCancelsInFlightAndQueued(t *testing.T) {
	f := newFixture(t, 1, 2)
	a, b := stale(), stale()
	started := make(chan struct{})
	f.push.EXPECT().RequestPosition(gomock.Any(), a).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	f.start(t, context.Background())
	f.tick(t, []position.StaleTrip{a}, "queued")
	receive(t, started)
	f.tick(t, []position.StaleTrip{b}, "queued")
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.pool.Stop(deadline); !errors.Is(err, context.Canceled) {
		t.Fatalf("Stop=%v", err)
	}
	if got := receive(t, f.requests); got != resultError {
		t.Fatal(got)
	}
	if len(f.requests) != 0 {
		t.Fatal("shutdown counted as cancellation by a received position")
	}
}

func TestPositionCancelsInFlightRequestWithOwnResult(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    func(context.Context) error
		result string
	}{
		{name: "context cancellation", err: context.Context.Err, result: resultCancelledInFlight},
		{name: "cancellation cause", err: context.Cause, result: resultCancelledInFlight},
		{name: "independent failure", err: func(context.Context) error { return errors.New("connection reset") }, result: resultError},
		{name: "independent timeout", err: func(context.Context) error { return context.DeadlineExceeded }, result: resultError},
		{name: "already accepted", err: func(context.Context) error { return nil }, result: resultSuccess},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, 1, 1)
			var logs bytes.Buffer
			recorder := tracetest.NewSpanRecorder()
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
			t.Cleanup(func() {
				if err := provider.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			f.pool = positions.New(positions.Config{Workers: 1, QueueSize: 1, StaleAfter: time.Minute, RequestTimeout: time.Minute},
				f.repo, f.push, f.ticker, f.observer, slog.New(slog.NewJSONHandler(&logs, nil)), provider.Tracer("test"))
			value := stale()
			started := make(chan context.Context, 1)
			release := make(chan struct{})
			f.push.EXPECT().RequestPosition(gomock.Any(), value).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
				started <- ctx
				<-ctx.Done()
				<-release
				if err := test.err(ctx); err != nil {
					return fmt.Errorf("transport: %w", err)
				}
				return nil
			})
			f.start(t, context.Background())
			f.tick(t, []position.StaleTrip{value}, "queued")
			requestCtx := receive(t, started)
			f.pool.Cancel(value.ID)
			f.pool.Cancel(value.ID)
			if !errors.Is(requestCtx.Err(), context.Canceled) {
				close(release)
				t.Fatal("in-flight request was not cancelled")
			}
			f.tick(t, []position.StaleTrip{value}, "duplicate")
			close(release)
			if got := receive(t, f.requests); got != test.result {
				t.Fatalf("result=%s want=%s", got, test.result)
			}
			if err := f.pool.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(f.requests) != 0 {
				t.Fatal("cancellation counted more than once")
			}
			wantError := test.result == resultError
			if strings.Contains(logs.String(), "position request failed") != wantError {
				t.Fatal("wrong failure log", logs.String())
			}
			var taskSpan sdktrace.ReadOnlySpan
			for _, span := range recorder.Ended() {
				if span.Name() == "positions.request" {
					taskSpan = span
				}
			}
			if taskSpan == nil || (taskSpan.Status().Code == codes.Error) != wantError || (len(taskSpan.Events()) > 0) != wantError {
				t.Fatal("wrong task span error status or events", taskSpan)
			}
		})
	}
}

func TestPositionCancelsHTTPCall(t *testing.T) {
	f := newFixture(t, 1, 1)
	started, disconnected := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		close(started)
		<-r.Context().Done()
		close(disconnected)
	}))
	t.Cleanup(server.Close)
	provider := noop.NewTracerProvider()
	gateway, err := push.New(server.URL, time.Minute, provider)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Close)
	f.pool = positions.New(positions.Config{Workers: 1, QueueSize: 1, StaleAfter: time.Minute, RequestTimeout: time.Minute},
		f.repo, gateway, f.ticker, f.observer, slog.New(slog.NewJSONHandler(io.Discard, nil)), provider.Tracer("test"))
	value := stale()
	f.start(t, context.Background())
	f.tick(t, []position.StaleTrip{value}, "queued")
	receive(t, started)
	f.pool.Cancel(value.ID)
	if got := receive(t, f.requests); got != resultCancelledInFlight {
		t.Fatal(got)
	}
	receive(t, disconnected)
}

func TestTaskSpanLinksToScan(t *testing.T) {
	f := newFixture(t, 1, 2)
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() {
		if err := provider.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	f.pool = positions.New(positions.Config{Workers: 1, QueueSize: 2, StaleAfter: time.Minute, RequestTimeout: time.Second}, f.repo, f.push, f.ticker, f.observer,
		slog.New(slog.NewJSONHandler(io.Discard, nil)), provider.Tracer("test"))
	f.push.EXPECT().RequestPosition(gomock.Any(), gomock.Any()).Return(nil)
	f.start(t, context.Background())
	f.tick(t, []position.StaleTrip{stale()}, "queued")
	receive(t, f.requests)
	if err := f.pool.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("spans=%d", len(spans))
	}
	var scan, task sdktrace.ReadOnlySpan
	for _, span := range spans {
		if span.Name() == "positions.scan" {
			scan = span
		}
		if span.Name() == "positions.request" {
			task = span
		}
	}
	if scan == nil || task == nil || task.Parent().IsValid() || len(task.Links()) != 1 || !task.Links()[0].SpanContext.Equal(scan.SpanContext()) {
		t.Fatal("task must link to scan without becoming its child")
	}
}

func TestCanceledOldTokenCannotRemoveReplacement(t *testing.T) {
	f := newFixture(t, 1, 3)
	a, b := stale(), stale()
	started, release := make(chan struct{}), make(chan struct{})
	f.push.EXPECT().RequestPosition(gomock.Any(), a).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	f.push.EXPECT().RequestPosition(gomock.Any(), b).Return(nil)
	f.start(t, context.Background())
	f.tick(t, []position.StaleTrip{a}, "queued")
	receive(t, started)
	f.tick(t, []position.StaleTrip{b}, "queued")
	f.pool.Cancel(b.ID)
	f.tick(t, []position.StaleTrip{b}, "queued")
	close(release)
	if err := f.pool.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{resultSuccess, "cancelled", resultSuccess} {
		if got := receive(t, f.requests); got != want {
			t.Fatalf("request=%s want=%s", got, want)
		}
	}
}

func TestScannerErrorDoesNotStopNextTick(t *testing.T) {
	f := newFixture(t, 1, 2)
	queried := make(chan struct{})
	f.repo.EXPECT().Stale(gomock.Any(), time.Minute).DoAndReturn(func(context.Context, time.Duration) ([]position.StaleTrip, error) {
		close(queried)
		return nil, errors.New("database temporarily down")
	})
	f.start(t, context.Background())
	f.ticker.ticks <- time.Now()
	receive(t, queried)
	f.push.EXPECT().RequestPosition(gomock.Any(), gomock.Any()).Return(nil)
	f.tick(t, []position.StaleTrip{stale()}, "queued")
	receive(t, f.requests)
}

type scanCompletions struct {
	*tracetest.SpanRecorder
	done chan struct{}
}

func (s *scanCompletions) OnEnd(span sdktrace.ReadOnlySpan) {
	s.SpanRecorder.OnEnd(span)
	if span.Name() == "positions.scan" {
		s.done <- struct{}{}
	}
}

func TestPositionReceivedDuringSelectionIsNotEnqueued(t *testing.T) {
	const (
		staleSnapshot = "stale snapshot"
		resultQueued  = "queued"
	)
	for _, name := range []string{staleSnapshot, "empty snapshot", "query failure"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, 1, 2)
			a, b := stale(), stale()
			scans := &scanCompletions{SpanRecorder: tracetest.NewSpanRecorder(), done: make(chan struct{}, 1)}
			provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(scans))
			t.Cleanup(func() {
				if err := provider.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			})
			f.pool = positions.New(positions.Config{Workers: 1, QueueSize: 2, StaleAfter: time.Minute, RequestTimeout: time.Minute},
				f.repo, f.push, f.ticker, f.observer, slog.New(slog.NewJSONHandler(io.Discard, nil)), provider.Tracer("test"))
			selected, release := make(chan struct{}), make(chan struct{})
			f.repo.EXPECT().Stale(gomock.Any(), time.Minute).DoAndReturn(func(ctx context.Context, _ time.Duration) ([]position.StaleTrip, error) {
				// The snapshot predates the position; delay its delivery to the scanner.
				snapshot := []position.StaleTrip{a, b}
				close(selected)
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				switch name {
				case "empty snapshot":
					return nil, nil
				case "query failure":
					return nil, errors.New("query failed after position arrived")
				default:
					return snapshot, nil
				}
			})
			if name == staleSnapshot {
				f.push.EXPECT().RequestPosition(gomock.Any(), b).Return(nil)
			}
			f.start(t, context.Background())
			f.ticker.ticks <- time.Now()
			receive(t, selected)
			// No task exists yet, but cancellation must invalidate this snapshot.
			f.pool.Cancel(a.ID)
			f.pool.Cancel(a.ID)
			close(release)
			receive(t, scans.done)
			if name == staleSnapshot {
				if got := receive(t, f.checks); got != resultQueued {
					t.Fatal(got)
				}
				if got := receive(t, f.requests); got != resultSuccess {
					t.Fatal(got)
				}
			}
			if len(f.checks) != 0 || len(f.requests) != 0 {
				t.Fatal("a discarded snapshot entry must not count as a queued or cancelled request")
			}

			// A later scan may find this trip stale again. Neither the old marker
			// nor cancellation outside a scan may suppress that new selection.
			f.pool.Cancel(a.ID)
			f.push.EXPECT().RequestPosition(gomock.Any(), a).Return(nil)
			f.tick(t, []position.StaleTrip{a}, resultQueued)
			receive(t, scans.done)
			if got := receive(t, f.requests); got != resultSuccess {
				t.Fatal(got)
			}
		})
	}
}

func TestCursorSurvivesChangesBetweenTicks(t *testing.T) {
	for _, test := range []struct {
		name         string
		equalTimes   bool
		moveBoundary bool
		insertBefore bool
		removeTail   bool
		emptyTick    bool
		failedTick   bool
	}{
		{name: "boundary disappeared"},
		{name: "equal timestamps", equalTimes: true},
		{name: "boundary moved", moveBoundary: true},
		{name: "new trip before boundary", insertBefore: true},
		{name: "tail disappeared", removeTail: true},
		{name: "empty tick", emptyTick: true},
		{name: "failed tick", failedTick: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newFixture(t, 1, 1)
			a, b, c, inserted := stale(), stale(), stale(), stale()
			a.ID, b.ID, c.ID = uuid.UUID{15: 1}, uuid.UUID{15: 2}, uuid.UUID{15: 3}
			a.LastActivityAt = time.Unix(1, 0).UTC()
			b.LastActivityAt, c.LastActivityAt = time.Unix(2, 0).UTC(), time.Unix(3, 0).UTC()
			inserted.LastActivityAt = time.Unix(0, 0).UTC()
			if test.equalTimes {
				b.LastActivityAt, c.LastActivityAt = a.LastActivityAt, a.LastActivityAt
			}
			started, release := make(chan struct{}), make(chan struct{})
			f.push.EXPECT().RequestPosition(gomock.Any(), a).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
				close(started)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			f.push.EXPECT().RequestPosition(gomock.Any(), b).Return(nil)
			f.start(t, context.Background())
			f.tick(t, []position.StaleTrip{a}, "queued")
			receive(t, started)
			f.tick(t, []position.StaleTrip{a, b, c}, "duplicate", "queued", "dropped")
			close(release)
			receive(t, f.requests)
			receive(t, f.requests)
			if test.emptyTick {
				f.tick(t, nil)
			}
			if test.failedTick {
				f.repo.EXPECT().Stale(gomock.Any(), time.Minute).Return(nil, errors.New("temporary scan failure"))
				f.ticker.ticks <- time.Now()
			}
			next, want := []position.StaleTrip{a, c}, c
			if test.removeTail || test.emptyTick {
				next, want = []position.StaleTrip{a}, a
			}
			if test.moveBoundary {
				b.LastActivityAt = time.Unix(4, 0).UTC()
				next = append(next, b)
				f.push.EXPECT().RequestPosition(gomock.Any(), b).Return(nil).AnyTimes()
			}
			if test.insertBefore {
				next = append([]position.StaleTrip{inserted}, next...)
			}
			called := make(chan uuid.UUID, 4)
			if want.ID != a.ID {
				f.push.EXPECT().RequestPosition(gomock.Any(), a).DoAndReturn(func(context.Context, position.StaleTrip) error {
					called <- a.ID
					return nil
				}).AnyTimes()
			}
			if test.insertBefore {
				f.push.EXPECT().RequestPosition(gomock.Any(), inserted).Return(nil).AnyTimes()
			}
			f.push.EXPECT().RequestPosition(gomock.Any(), want).DoAndReturn(func(context.Context, position.StaleTrip) error {
				called <- want.ID
				return nil
			})
			f.tick(t, next, "queued")
			if got := receive(t, called); got != want.ID {
				t.Fatal("wrong continuation", got)
			}
			receive(t, f.requests)
		})
	}
}

func TestCursorWrapsWithinOneTickWithoutRepeatingTrips(t *testing.T) {
	f := newFixture(t, 1, 10)
	trips := make([]position.StaleTrip, 12)
	for i := range trips {
		trips[i] = stale()
		trips[i].LastActivityAt = time.Unix(int64(i+1), 0).UTC()
	}
	started, release := make(chan struct{}), make(chan struct{})
	f.push.EXPECT().RequestPosition(gomock.Any(), trips[0]).DoAndReturn(func(ctx context.Context, _ position.StaleTrip) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	for _, value := range trips[1:11] {
		f.push.EXPECT().RequestPosition(gomock.Any(), value).Return(nil)
	}
	f.start(t, context.Background())
	f.tick(t, trips[:1], "queued")
	receive(t, started)
	results := make([]string, len(trips))
	for i := range results {
		results[i] = "queued"
	}
	results[0], results[len(results)-1] = "duplicate", "dropped"
	f.tick(t, trips, results...)
	close(release)
	for range 11 {
		receive(t, f.requests)
	}
	// The old boundary is trip 11; a single tick must visit 12, then 1 and 2.
	called := make(chan uuid.UUID, 3)
	want := []position.StaleTrip{trips[11], trips[0], trips[1]}
	for _, value := range want {
		f.push.EXPECT().RequestPosition(gomock.Any(), value).DoAndReturn(func(_ context.Context, trip position.StaleTrip) error {
			called <- trip.ID
			return nil
		})
	}
	f.tick(t, []position.StaleTrip{trips[0], trips[1], trips[11]}, "queued", "queued", "queued")
	for _, value := range want {
		if got := receive(t, called); got != value.ID {
			t.Fatalf("wrong circular order: got=%s want=%s", got, value.ID)
		}
		receive(t, f.requests)
	}
	if err := f.pool.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.checks) != 0 || len(f.requests) != 0 {
		t.Fatal("scanner repeated a trip within the same tick")
	}
}
