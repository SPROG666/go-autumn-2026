//go:build integration

package kafka

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/goleak"

	"github.com/SPROG666/go-autumn-2026/internal/config"
	"github.com/SPROG666/go-autumn-2026/internal/consumer/tripcommands"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type commandCreator func(context.Context, uuid.UUID, trip.CreateParams) (bool, error)

func (f commandCreator) Execute(ctx context.Context, id uuid.UUID, params trip.CreateParams) (bool, error) {
	return f(ctx, id, params)
}

func testTopic(t *testing.T, ctx context.Context, admin *kgo.Client) string {
	t.Helper()
	topic := "tripgo-partitions-test-" + uuid.NewString()
	request := kmsg.NewPtrCreateTopicsRequest()
	request.Topics = []kmsg.CreateTopicsRequestTopic{{Topic: topic, NumPartitions: 2, ReplicationFactor: 1}}
	response, err := request.RequestWith(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(response.Topics) != 1 || response.Topics[0].ErrorCode != 0 {
		t.Fatalf("create test topic: %+v", response.Topics)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		request := kmsg.NewPtrDeleteTopicsRequest()
		request.TopicNames = []string{topic}
		request.Topics = []kmsg.DeleteTopicsRequestTopic{{Topic: &topic}}
		response, err := request.RequestWith(cleanup, admin)
		if err != nil {
			t.Error(err)
		} else if len(response.Topics) != 1 || response.Topics[0].ErrorCode != 0 {
			t.Errorf("delete test-created topic: %+v", response.Topics)
		}
	})
	return topic
}

func awaitBroker(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("Kafka synchronization timed out", ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestIndependentPartitionsSurviveRebalance(t *testing.T) {
	baseline := goleak.IgnoreCurrent()
	t.Cleanup(func() { goleak.VerifyNone(t, baseline) })
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := kgo.NewClient(kgo.SeedBrokers(cfg.BrokerBrokers...), kgo.RecordPartitioner(kgo.ManualPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	topic := testTopic(t, ctx, admin)
	broker, err := New(Config{Brokers: cfg.BrokerBrokers, Topic: topic, Group: topic, Timeout: 3 * time.Second, BatchSize: 1}, noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := broker.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	slowID := uuid.New()
	started, release := make(chan struct{}), make(chan struct{})
	startSlow := sync.OnceFunc(func() { close(started) })
	releaseSlow := sync.OnceFunc(func() { close(release) })
	creator := commandCreator(func(ctx context.Context, id uuid.UUID, _ trip.CreateParams) (bool, error) {
		if id == slowID {
			startSlow()
			select {
			case <-release:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		return false, nil
	})
	consumer, err := tripcommands.New(tripcommands.Config{DLQTopic: topic, Workers: 2, Timeout: 20 * time.Second}, broker, creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	consumer.Start(context.Background())
	t.Cleanup(func() {
		releaseSlow()
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := consumer.Stop(cleanup); err != nil {
			t.Error(err)
		}
	})
	publish := func(partition int32, id uuid.UUID) {
		t.Helper()
		coordinate, price := float64(0), int64(10)
		command := tripcommands.Command{
			CommandID: id, UserID: uuid.New(), DriverID: uuid.New(), Price: &price, IssuedAt: time.Now().UTC(),
			StartPoint: &tripcommands.Point{Latitude: &coordinate, Longitude: &coordinate},
			EndPoint:   &tripcommands.Point{Latitude: &coordinate, Longitude: &coordinate},
		}
		value, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		if err := admin.ProduceSync(ctx, &kgo.Record{Topic: topic, Partition: partition, Key: []byte(command.DriverID.String()), Value: value}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
	committed := func(partition int32, offset int64) bool {
		return broker.client.CommittedOffsets()[topic][partition].Offset == offset
	}
	publish(0, slowID)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("slow command did not start", ctx.Err())
	}
	publish(0, uuid.New())
	publish(1, uuid.New())
	awaitBroker(t, ctx, func() bool { return committed(1, 1) })
	// This command is published after the previous fast command was committed.
	// Its poll and commit must not wait for the still blocked partition zero.
	publish(1, uuid.New())
	awaitBroker(t, ctx, func() bool { return committed(1, 2) })
	if committed(0, 1) || committed(0, 2) {
		t.Fatal("slow partition committed before processing finished")
	}
	_, generation := broker.client.GroupMetadata()
	broker.client.ForceRebalance()
	releaseSlow()
	awaitBroker(t, ctx, func() bool {
		_, next := broker.client.GroupMetadata()
		return next > generation
	})
	awaitBroker(t, ctx, func() bool { return committed(0, 2) })
	publish(1, uuid.New())
	awaitBroker(t, ctx, func() bool { return committed(1, 3) })
}
