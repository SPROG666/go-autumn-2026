package push_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/uuid"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace/noop"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/gateway/push"
	pushv1 "github.com/SPROG666/go-autumn-2026/internal/generated/push/v1"
)

type grpcPushServer struct {
	pushv1.UnimplementedPushServiceServer
	send func(context.Context, *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error)
}

func (s *grpcPushServer) SendPush(ctx context.Context, r *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
	return s.send(ctx, r)
}

func TestGRPCGateway(t *testing.T) {
	for _, code := range []codes.Code{codes.OK, codes.Unavailable, codes.DeadlineExceeded, codes.ResourceExhausted, codes.Canceled} {
		t.Run(code.String(), func(t *testing.T) {
			ctx := context.Background()
			var lc net.ListenConfig
			listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			server := grpc.NewServer()
			value := position.StaleTrip{ID: uuid.New(), DriverID: uuid.New()}
			pushv1.RegisterPushServiceServer(server, &grpcPushServer{send: func(_ context.Context, r *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
				if _, err := uuid.Parse(r.RequestId); err != nil || r.RecipientId != value.DriverID.String() || r.Kind != pushv1.PushKind_PUSH_KIND_REQUEST_POSITION || r.Data["trip_id"] != value.ID.String() {
					t.Error(r)
				}
				if code != codes.OK {
					return nil, status.Error(code, "injected")
				}
				return &pushv1.SendPushResponse{}, nil
			}})
			done := make(chan error, 1)
			go func() { done <- server.Serve(listener) }()
			t.Cleanup(func() { server.GracefulStop(); <-done })
			gateway, err := push.NewGRPC(listener.Addr().String(), time.Second, noop.NewTracerProvider(), metricnoop.NewMeterProvider().Meter("test"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(gateway.Close)
			for range 2 {
				err = gateway.RequestPosition(ctx, value)
				var rpc *push.RPCError
				if code == codes.OK {
					if err != nil {
						t.Fatal(err)
					}
				} else if !errors.As(err, &rpc) || rpc.Code != code {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestGRPCGatewayDeadlineAndCancellation(t *testing.T) {
	ctx := context.Background()
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer()
	pushv1.RegisterPushServiceServer(server, &grpcPushServer{send: func(ctx context.Context, _ *pushv1.SendPushRequest) (*pushv1.SendPushResponse, error) {
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	}})
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.GracefulStop(); <-done })
	gateway, err := push.NewGRPC(listener.Addr().String(), 20*time.Millisecond, noop.NewTracerProvider(), metricnoop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gateway.Close)
	if err := gateway.RequestPosition(ctx, position.StaleTrip{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := gateway.RequestPosition(cancelled, position.StaleTrip{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
