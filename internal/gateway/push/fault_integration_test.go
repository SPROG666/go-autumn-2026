//go:build integration

package push_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/SPROG666/go-autumn-2026/internal/config"
	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/gateway/push"
	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
	"github.com/SPROG666/go-autumn-2026/internal/infra/telemetry"
	"github.com/SPROG666/go-autumn-2026/internal/worker/positions"
)

type faultTrips []position.StaleTrip

func (trips faultTrips) Stale(context.Context, time.Duration) ([]position.StaleTrip, error) {
	return trips, nil
}

type faultTicker struct{ ch chan time.Time }

func (t *faultTicker) C() <-chan time.Time { return t.ch }
func (*faultTicker) Stop()                 {}

type faultObserver struct {
	*telemetry.PositionObserver
	done chan struct{}
}

func (o *faultObserver) Requested(ctx context.Context, result string, duration time.Duration) {
	o.PositionObserver.Requested(ctx, result, duration)
	o.done <- struct{}{}
}

// Explicit opt-in: this temporarily changes the shared local Push Service.
func TestLab05PushFaultExperiment(t *testing.T) {
	if os.Getenv("LAB05_FAULT_TEST") != "1" {
		t.Skip("set LAB05_FAULT_TEST=1 to run the local Push fault experiment")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	admin := os.Getenv("PUSH_ADMIN_URL")
	if admin == "" {
		admin = cfg.PushHTTPURL
	}
	parsed, err := url.Parse(admin)
	if err != nil || parsed.Scheme != "http" || (parsed.Hostname() != "localhost" && (net.ParseIP(parsed.Hostname()) == nil || !net.ParseIP(parsed.Hostname()).IsLoopback())) {
		t.Fatal("Push admin must be a local HTTP endpoint")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	patch := func(body string) error {
		request, err := http.NewRequest(http.MethodPost, admin+"/admin/behaviour", bytes.NewBufferString(body)) // #nosec G704 -- loopback endpoint checked above
		if err != nil {
			return err
		}
		request.Header.Set("Content-Type", "application/json")
		response, err := client.Do(request) // #nosec G704 -- loopback endpoint checked above
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode/100 != 2 {
			return fmt.Errorf("admin status %d", response.StatusCode)
		}
		return nil
	}
	t.Cleanup(func() {
		if err := patch(`{"fail_rate":0,"latency_ms":0}`); err != nil {
			t.Errorf("reset Push behaviour: %v", err)
		}
		client.CloseIdleConnections()
	})
	if err := patch(`{"fail_rate":0.5,"latency_ms":2000}`); err != nil {
		t.Fatal(err)
	}
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	meter := provider.Meter("fault-test")
	base, err := push.NewGRPC(cfg.PushGRPCAddr, time.Second, noop.NewTracerProvider(), meter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(base.Close)
	decisions, err := meter.Int64Counter("tripgo.ratelimit.decisions")
	if err != nil {
		t.Fatal(err)
	}
	retries, err := meter.Int64Counter("tripgo.retry.attempts")
	if err != nil {
		t.Fatal(err)
	}
	limited := push.WithResilience(base, resilience.Retry{Backoff: resilience.Backoff{Initial: 100 * time.Millisecond, Max: time.Second, Multiplier: 2, Jitter: .2}, Attempts: 3, Counter: retries}, resilience.NewLimiter(1, 1, decisions, nil))
	type sender interface {
		RequestPosition(context.Context, position.StaleTrip) error
	}
	run := func(name string, gateway sender) {
		observer, err := telemetry.NewPositionObserver(provider.Meter(name))
		if err != nil {
			t.Fatal(err)
		}
		observed := &faultObserver{PositionObserver: observer, done: make(chan struct{}, 6)}
		ticker := &faultTicker{ch: make(chan time.Time, 1)}
		trips := make(faultTrips, 0, 6)
		for range 6 {
			trips = append(trips, position.StaleTrip{ID: uuid.New(), DriverID: uuid.New()})
		}
		pool := positions.New(positions.Config{Workers: 4, QueueSize: 6, StaleAfter: time.Second, RequestTimeout: time.Second}, trips, gateway, ticker, observed, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewTracerProvider().Tracer("test"))
		pool.Start(context.Background())
		start := time.Now()
		ticker.ch <- time.Now()
		for range 6 {
			select {
			case <-observed.done:
			case <-time.After(5 * time.Second):
				t.Fatal("position pool timed out")
			}
		}
		if err := pool.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: tasks=6 workers=4 duration=%s task_budget=1s", name, time.Since(start).Round(time.Millisecond))
	}
	run("before", base)
	run("after", limited)
	logFaultMetrics(t, reader)
}

func logFaultMetrics(t *testing.T, reader *sdkmetric.ManualReader) {
	t.Helper()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &data); err != nil {
		t.Fatal(err)
	}
	for _, scope := range data.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "tripgo.ratelimit.decisions" && m.Name != "tripgo.retry.attempts" && m.Name != "tripgo.position_requests" && m.Name != "tripgo.stale_checks" {
				continue
			}
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, point := range sum.DataPoints {
					result, _ := point.Attributes.Value(attribute.Key("result"))
					t.Logf("scope=%s metric=%s result=%s value=%d", scope.Scope.Name, m.Name, result.AsString(), point.Value)
				}
			}
		}
	}
}
