package push

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	pushv1 "github.com/SPROG666/go-autumn-2026/internal/generated/push/v1"
)

type RPCError struct {
	Code codes.Code
	Err  error
}

func (e *RPCError) Error() string { return fmt.Sprintf("push gRPC %s: %v", e.Code, e.Err) }
func (e *RPCError) Unwrap() error { return e.Err }
func (e *RPCError) LogValue() slog.Value {
	return slog.GroupValue(slog.String("grpc.code", e.Code.String()), slog.String("message", e.Err.Error()))
}

type GRPCGateway struct {
	conn     *grpc.ClientConn
	client   pushv1.PushServiceClient
	timeout  time.Duration
	duration metric.Float64Histogram
}

func NewGRPC(address string, timeout time.Duration, provider trace.TracerProvider, meter metric.Meter) (*GRPCGateway, error) {
	if _, _, err := net.SplitHostPort(address); err != nil || timeout <= 0 {
		return nil, errors.New("push gRPC address or timeout is invalid")
	}
	duration, err := meter.Float64Histogram("rpc.client.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("RPC client metric: %w", err)
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithStatsHandler(otelgrpc.NewClientHandler(otelgrpc.WithTracerProvider(provider), otelgrpc.WithPropagators(propagation.TraceContext{}))))
	if err != nil {
		return nil, fmt.Errorf("create push gRPC client: %w", err)
	}
	return &GRPCGateway{conn: conn, client: pushv1.NewPushServiceClient(conn), timeout: timeout, duration: duration}, nil
}

func (g *GRPCGateway) RequestPosition(ctx context.Context, value position.StaleTrip) error {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	id, err := uuid.NewRandom()
	if err != nil {
		return fmt.Errorf("generate push ID: %w", err)
	}
	started := time.Now()
	_, err = g.client.SendPush(ctx, &pushv1.SendPushRequest{RequestId: id.String(), RecipientId: value.DriverID.String(), Kind: pushv1.PushKind_PUSH_KIND_REQUEST_POSITION, Data: map[string]string{"trip_id": value.ID.String()}})
	g.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attribute.String("rpc.method", pushv1.PushService_SendPush_FullMethodName), attribute.Int("rpc.grpc.status_code", int(status.Code(err)))))
	if err != nil {
		return &RPCError{Code: status.Code(err), Err: errors.Join(err, ctx.Err())}
	}
	return nil
}
func (g *GRPCGateway) Close() { _ = g.conn.Close() }
