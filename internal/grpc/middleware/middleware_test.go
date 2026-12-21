package middleware_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/SPROG666/go-autumn-2026/internal/grpc/middleware"
	"github.com/SPROG666/go-autumn-2026/internal/infra/telemetry"
)

const panicService = "panic"

type healthService struct {
	healthv1.UnimplementedHealthServer
}

func (*healthService) Check(_ context.Context, r *healthv1.HealthCheckRequest) (*healthv1.HealthCheckResponse, error) {
	switch r.Service {
	case panicService:
		panic("private panic")
	case "error":
		return nil, status.Error(codes.Unavailable, "temporarily unavailable")
	}
	return &healthv1.HealthCheckResponse{Status: healthv1.HealthCheckResponse_SERVING}, nil
}

func TestRPCSignalsAndRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exporter := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() {
		if err := tp.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() {
		if err := mp.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	var logs bytes.Buffer
	logger := telemetry.NewLogger(&logs, slog.LevelInfo, "test")
	options, err := middleware.Options(logger, tp, mp.Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(options...)
	healthv1.RegisterHealthServer(server, &healthService{})
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.GracefulStop(); <-done })
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	traceID := "4bf92f3577b34da6a3ce929d0e0e4736"
	requestCtx := metadata.AppendToOutgoingContext(ctx, "traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	for _, test := range []struct {
		name string
		code codes.Code
	}{{"ok", codes.OK}, {"error", codes.Unavailable}, {panicService, codes.Internal}} {
		_, err := healthv1.NewHealthClient(conn).Check(requestCtx, &healthv1.HealthCheckRequest{Service: test.name})
		if status.Code(err) != test.code {
			t.Fatal(err)
		}
		if test.name == panicService && strings.Contains(status.Convert(err).Message(), "private") {
			t.Fatal("panic leaked")
		}
	}
	server.GracefulStop()
	var data metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &data); err != nil {
		t.Fatal(err)
	}
	count := uint64(0)
	for _, scope := range data.ScopeMetrics {
		for _, measurement := range scope.Metrics {
			if measurement.Name == "rpc.server.duration" {
				for _, point := range measurement.Data.(metricdata.Histogram[float64]).DataPoints {
					method, ok := point.Attributes.Value("rpc.method")
					if !ok || method.AsString() != "/grpc.health.v1.Health/Check" {
						t.Fatal(method)
					}
					if _, ok := point.Attributes.Value("rpc.grpc.status_code"); !ok {
						t.Fatal("missing RPC status")
					}
					count += point.Count
				}
			}
		}
	}
	if count != 3 {
		t.Fatal(count)
	}
	spans := exporter.GetSpans()
	if len(spans) != 3 {
		t.Fatal(len(spans))
	}
	for _, span := range spans {
		if span.SpanContext.TraceID().String() != traceID {
			t.Fatal(span)
		}
	}
	requestLogs := 0
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["msg"] == "gRPC request handled" {
			requestLogs++
			if entry["trace_id"] != traceID || entry["span_id"] == "" {
				t.Fatal(entry)
			}
		}
	}
	if requestLogs != 3 {
		t.Fatal(requestLogs)
	}
}
