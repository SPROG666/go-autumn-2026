package middleware

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func Options(logger *slog.Logger, provider trace.TracerProvider, meter metric.Meter) ([]grpc.ServerOption, error) {
	duration, err := meter.Float64Histogram("rpc.server.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("RPC server metric: %w", err)
	}
	observe := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		start := time.Now()
		result, err := next(ctx, req)
		code := status.Code(err)
		duration.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attribute.String("rpc.method", info.FullMethod), attribute.Int("rpc.grpc.status_code", int(code))))
		level := slog.LevelInfo
		if code != codes.OK {
			level = slog.LevelError
		}
		logger.Log(ctx, level, "gRPC request handled", "rpc.method", info.FullMethod, "rpc.grpc.status_code", code.String(), "duration_ms", time.Since(start).Milliseconds(), "error", err)
		return result, err
	}
	recoverPanic := func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (result any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				logger.ErrorContext(ctx, "gRPC request panic", "panic_type", fmt.Sprintf("%T", recovered), "stack", string(debug.Stack()))
				result, err = nil, status.Error(codes.Internal, "internal server error")
			}
		}()
		return next(ctx, req)
	}
	return []grpc.ServerOption{grpc.StatsHandler(otelgrpc.NewServerHandler(otelgrpc.WithTracerProvider(provider), otelgrpc.WithPropagators(propagation.TraceContext{}))), grpc.ChainUnaryInterceptor(observe, recoverPanic)}, nil
}
