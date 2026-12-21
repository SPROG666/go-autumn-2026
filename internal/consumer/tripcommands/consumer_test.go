package tripcommands_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/consumer/tripcommands"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }
func wait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("synchronization timed out")
	}
}

func TestPartitionConcurrencyOrderAndGracefulStop(t *testing.T) {
	ctrl := gomock.NewController(t)
	broker := NewMockbroker(ctrl)
	creator := NewMockcreator(ctrl)
	consumer, err := tripcommands.New(tripcommands.Config{DLQTopic: dlqTopic, Workers: 2, Timeout: time.Minute}, broker, creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	first, second, other := validRecord(t), validRecord(t), validRecord(t)
	first.Partition, second.Partition, other.Partition = 0, 0, 1
	first.Offset, second.Offset, other.Offset = 1, 2, 1
	var a, b tripcommands.Command
	if err := json.Unmarshal(first.Value, &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(other.Value, &b); err != nil {
		t.Fatal(err)
	}
	started, release, parallel := make(chan struct{}), make(chan struct{}), make(chan struct{})
	creator.EXPECT().Execute(gomock.Any(), a.CommandID, gomock.Any()).DoAndReturn(func(ctx context.Context, _ uuid.UUID, _ trip.CreateParams) (bool, error) {
		close(started)
		select {
		case <-release:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	creator.EXPECT().Execute(gomock.Any(), b.CommandID, gomock.Any()).DoAndReturn(func(context.Context, uuid.UUID, trip.CreateParams) (bool, error) { close(parallel); return false, nil })
	broker.EXPECT().Poll(gomock.Any()).Return([]message.Record{first, second, other}, nil)
	broker.EXPECT().Poll(gomock.Any()).DoAndReturn(func(ctx context.Context) ([]message.Record, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}).AnyTimes()
	broker.EXPECT().Pause(gomock.Any()).Times(2)
	broker.EXPECT().Resume(gomock.Any()).Times(2)
	broker.EXPECT().RebalancePending().Return(nil).AnyTimes()
	broker.EXPECT().Lag().Return(int64(0)).AnyTimes()
	broker.EXPECT().Commit(gomock.Any(), first).Return(nil)
	broker.EXPECT().Commit(gomock.Any(), other).Return(nil)
	broker.EXPECT().Rewind(second)
	broker.EXPECT().Release().AnyTimes()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	consumer.Start(ctx)
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := consumer.Stop(cleanup); err != nil {
			t.Error(err)
		}
	})
	wait(t, started)
	wait(t, parallel)
	cancel()
	close(release)
	cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := consumer.Stop(cleanup); err != nil {
		t.Fatal(err)
	}
}
