//go:build integration

package trip_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/goleak"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/SPROG666/go-autumn-2026/internal/config"
	"github.com/SPROG666/go-autumn-2026/internal/container"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
)

func freeAddress(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func appHTTP(t *testing.T, ctx context.Context, method, url string, body []byte) []byte {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode >= 300 {
		t.Fatalf("HTTP status=%d body=%s err=%v", response.StatusCode, data, err)
	}
	return data
}

func TestLab04HTTPGRPCAndRealKafka(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	t.Cleanup(func() { http.DefaultTransport.(*http.Transport).CloseIdleConnections() })
	f := database(t)
	cfg := isolatedConfig(t, f)
	cfg.HTTPAddr = freeAddress(t)
	cfg.GRPCAddr = freeAddress(t)
	cfg.ConsumerGroup = "trip-service-test-" + uuid.NewString()
	cfg.PositionCheckInterval = time.Hour
	cfg.ShutdownTimeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	app, err := container.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	app.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Run(runCtx) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(15 * time.Second):
			t.Error("app shutdown timed out")
		}
	})
	conn, err := grpc.NewClient(cfg.GRPCAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	client := tripv1.NewTripServiceClient(conn)
	base := "http://" + cfg.HTTPAddr
	appHTTP(t, ctx, http.MethodGet, base+"/health", nil)
	created, err := client.CreateTrip(ctx, &tripv1.CreateTripRequest{UserId: uuid.NewString(), DriverId: uuid.NewString(), StartPoint: &tripv1.Coordinates{Latitude: 1, Longitude: 2}, EndPoint: &tripv1.Coordinates{Latitude: 3, Longitude: 4}, Price: 100})
	if err != nil {
		t.Fatal(err)
	}
	var httpTrip struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Price  int64  `json:"price"`
	}
	if err := json.Unmarshal(appHTTP(t, ctx, http.MethodGet, base+"/api/v1/trips/"+created.Id, nil), &httpTrip); err != nil || httpTrip.ID != created.Id || httpTrip.Price != created.Price || httpTrip.Status != "active" {
		t.Fatal(httpTrip, err)
	}
	point, err := client.AddPosition(ctx, &tripv1.AddPositionRequest{TripId: created.Id, Coordinates: &tripv1.Coordinates{Latitude: 1, Longitude: 2}, RecordedAt: timestamppb.Now()})
	if err != nil {
		t.Fatal(err)
	}
	route, err := client.ListPositions(ctx, &tripv1.ListPositionsRequest{TripId: created.Id})
	if err != nil || len(route.GetPositions()) != 1 || route.Positions[0].Id != point.Id {
		t.Fatal(route, err)
	}
	appHTTP(t, ctx, http.MethodGet, base+"/api/v1/trips/"+created.Id+"/positions", nil)
	broker, err := kgo.NewClient(kgo.SeedBrokers(cfg.BrokerBrokers...), kgo.ConsumeTopics(cfg.TripEventsTopic, cfg.TripCommandsDLQTopic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.RecordRetries(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	finished, err := client.FinishTrip(ctx, &tripv1.FinishTripRequest{TripId: created.Id})
	if err != nil || finished.Status != tripv1.TripStatus_TRIP_STATUS_COMPLETED {
		t.Fatal(finished, err)
	}
	checkKafkaFlow(t, ctx, f, cfg, broker, created.Id)
	if _, err := client.GetTrip(ctx, &tripv1.GetTripRequest{TripId: created.Id}); err != nil {
		t.Fatal(err)
	}
}

func checkKafkaFlow(t *testing.T, ctx context.Context, f *databaseFixture, cfg config.Config, broker *kgo.Client, createdID string) {
	t.Helper()
	command1, driver1, command2, driver2 := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	command := func(id, driver uuid.UUID) []byte {
		body := fmt.Sprintf(`{"command_id":%q,"user_id":%q,"driver_id":%q,"start_point":{"latitude":0,"longitude":0},"end_point":{"latitude":1,"longitude":2},"price":10,"issued_at":"2026-01-01T00:00:00Z"}`, id.String(), uuid.NewString(), driver.String())
		return []byte(body)
	}
	body1, body2 := command(command1, driver1), command(command2, driver2)
	broken := []byte("invalid-json-" + uuid.NewString())
	for _, record := range []*kgo.Record{{Topic: cfg.TripCommandsTopic, Key: []byte(driver1.String()), Value: body1}, {Topic: cfg.TripCommandsTopic, Key: []byte(driver1.String()), Value: body1}, {Topic: cfg.TripCommandsTopic, Key: []byte(driver2.String()), Value: broken}, {Topic: cfg.TripCommandsTopic, Key: []byte(driver2.String()), Value: body2}} {
		if err := broker.ProduceSync(ctx, record).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	eventFound, dlqFound := false, false
	for !eventFound || !dlqFound {
		fetches := broker.PollRecords(ctx, 100)
		if ctx.Err() != nil {
			t.Fatal("events/DLQ not observed", ctx.Err())
		}
		for _, record := range fetches.Records() {
			if record.Topic == cfg.TripEventsTopic && string(record.Key) == createdID {
				var event map[string]any
				if err := json.Unmarshal(record.Value, &event); err != nil || event["trip_id"] != createdID || event["event_type"] != "trip.completed" {
					t.Fatal(event, err)
				}
				eventFound = true
			}
			if record.Topic == cfg.TripCommandsDLQTopic && bytes.Equal(record.Value, broken) {
				headers := map[string]string{}
				for _, header := range record.Headers {
					headers[header.Key] = string(header.Value)
				}
				for _, key := range []string{"dlq.reason", "dlq.error", "dlq.original_topic", "dlq.original_partition", "dlq.original_offset", "dlq.occurred_at"} {
					if headers[key] == "" {
						t.Fatal("missing DLQ header", key)
					}
				}
				dlqFound = true
			}
		}
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var count int
		err := f.pool.QueryRow(ctx, "SELECT count(*) FROM processed_commands WHERE command_id=ANY($1)", []uuid.UUID{command1, command2}).Scan(&count)
		if err != nil {
			t.Fatal(err)
		}
		if count == 2 {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("Kafka commands were not created", ctx.Err())
		}
	}
	for _, driver := range []uuid.UUID{driver1, driver2} {
		var count int
		if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM trips WHERE driver_id=$1", driver).Scan(&count); err != nil || count != 1 {
			t.Fatal(count, err)
		}
	}
}

func isolatedConfig(t *testing.T, f *databaseFixture) config.Config {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	databaseURL, err := url.Parse(cfg.DatabaseURL)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	query := databaseURL.Query()
	query.Set("search_path", f.pool.Config().ConnConfig.RuntimeParams["search_path"])
	databaseURL.RawQuery = query.Encode()
	cfg.DatabaseURL = databaseURL.String()
	return cfg
}

func TestBrokerUnavailableKeepsHTTPWorking(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	t.Cleanup(func() { http.DefaultTransport.(*http.Transport).CloseIdleConnections() })
	f := database(t)
	cfg := isolatedConfig(t, f)
	cfg.HTTPAddr = freeAddress(t)
	cfg.GRPCAddr = freeAddress(t)
	cfg.BrokerBrokers = []string{"127.0.0.1:1"}
	cfg.BrokerTimeout = time.Second
	cfg.ShutdownTimeout = 2 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	app, err := container.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Run(runCtx) }()
	t.Cleanup(func() {
		start := time.Now()
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("shutdown exceeded budget")
		}
		if time.Since(start) > 3*time.Second {
			t.Error("slow shutdown")
		}
	})
	conn, err := grpc.NewClient(cfg.GRPCAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := healthv1.NewHealthClient(conn).Check(ctx, &healthv1.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatal(err)
	}
	body := []byte(fmt.Sprintf(`{"user_id":%q,"driver_id":%q,"start_point":{"latitude":1,"longitude":2},"end_point":{"latitude":3,"longitude":4},"price":10}`, uuid.NewString(), uuid.NewString()))
	var value struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	base := "http://" + cfg.HTTPAddr
	if err := json.Unmarshal(appHTTP(t, ctx, http.MethodPost, base+"/api/v1/trips", body), &value); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(appHTTP(t, ctx, http.MethodPost, base+"/api/v1/trips/"+value.ID+"/finish", nil), &value); err != nil || value.Status != "completed" {
		t.Fatal(value, err)
	}
	id, err := uuid.Parse(value.ID)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := f.repo.Get(ctx, id)
	if err != nil || saved.FinishedAt == nil {
		t.Fatal(saved, err)
	}
	var pending bool
	if err := f.pool.QueryRow(ctx, `SELECT published_at IS NULL FROM outbox_events WHERE aggregate_id=$1`, id).Scan(&pending); err != nil || !pending {
		t.Fatalf("outbox event was not retained while broker was unavailable: pending=%v error=%v", pending, err)
	}
	appHTTP(t, ctx, http.MethodGet, base+"/ready", nil)
}
