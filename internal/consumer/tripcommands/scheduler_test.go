package tripcommands_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/consumer/tripcommands"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type schedulerFixture struct {
	consumer    *tripcommands.Consumer
	broker      *Mockbroker
	creator     *Mockcreator
	records     chan []message.Record
	rebalance   chan struct{}
	pollStopped chan struct{}
}

func newSchedulerFixture(t *testing.T, workers int) *schedulerFixture {
	t.Helper()
	ctrl := gomock.NewController(t)
	f := &schedulerFixture{
		broker: NewMockbroker(ctrl), creator: NewMockcreator(ctrl),
		records: make(chan []message.Record, 1), rebalance: make(chan struct{}, 1),
		pollStopped: make(chan struct{}, 1),
	}
	var err error
	f.consumer, err = tripcommands.New(tripcommands.Config{DLQTopic: dlqTopic, Workers: workers, Timeout: time.Minute}, f.broker, f.creator, slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	f.broker.EXPECT().Poll(gomock.Any()).DoAndReturn(func(ctx context.Context) ([]message.Record, error) {
		select {
		case records := <-f.records:
			return records, nil
		case <-ctx.Done():
			select {
			case f.pollStopped <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		}
	}).AnyTimes()
	f.broker.EXPECT().RebalancePending().Return(f.rebalance).AnyTimes()
	f.broker.EXPECT().Lag().Return(int64(0)).AnyTimes()
	return f
}

func (f *schedulerFixture) start(t *testing.T) {
	t.Helper()
	f.consumer.Start(context.Background())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f.consumer.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
}

func commandID(t *testing.T, record message.Record) uuid.UUID {
	t.Helper()
	var command tripcommands.Command
	if err := json.Unmarshal(record.Value, &command); err != nil {
		t.Fatal(err)
	}
	return command.CommandID
}

func TestSlowPartitionDoesNotBlockLaterPolls(t *testing.T) {
	f := newSchedulerFixture(t, 2)
	slow, slowNext, fast, fastNext := validRecord(t), validRecord(t), validRecord(t), validRecord(t)
	slow.Partition, slowNext.Partition, fast.Partition, fastNext.Partition = 0, 0, 1, 1
	slow.Offset, slowNext.Offset, fast.Offset, fastNext.Offset = 1, 2, 1, 2
	started, release, fastReady, nextFastDone, slowDone := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseSlow := sync.OnceFunc(func() { close(release) })
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, slow), gomock.Any()).DoAndReturn(func(ctx context.Context, _ uuid.UUID, _ trip.CreateParams) (bool, error) {
		close(started)
		select {
		case <-release:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, slowNext), gomock.Any()).DoAndReturn(func(context.Context, uuid.UUID, trip.CreateParams) (bool, error) {
		select {
		case <-release:
		default:
			t.Error("same-partition messages processed concurrently")
		}
		return false, nil
	})
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, fast), gomock.Any()).Return(false, nil)
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, fastNext), gomock.Any()).Return(false, nil)
	firstSlowCommit := f.broker.EXPECT().Commit(gomock.Any(), slow).Return(nil)
	f.broker.EXPECT().Commit(gomock.Any(), slowNext).DoAndReturn(func(context.Context, message.Record) error { close(slowDone); return nil }).After(firstSlowCommit)
	f.broker.EXPECT().Commit(gomock.Any(), fast).Return(nil)
	f.broker.EXPECT().Commit(gomock.Any(), fastNext).Return(nil)
	f.broker.EXPECT().Pause(int32(0))
	f.broker.EXPECT().Pause(int32(1)).Times(2)
	f.broker.EXPECT().Resume(int32(0))
	firstResume := f.broker.EXPECT().Resume(int32(1)).Do(func(int32) { close(fastReady) })
	f.broker.EXPECT().Resume(int32(1)).Do(func(int32) { close(nextFastDone) }).After(firstResume)
	f.broker.EXPECT().Release().AnyTimes()
	f.records <- []message.Record{slow, slowNext, fast}
	f.start(t)
	t.Cleanup(releaseSlow)
	wait(t, started)
	wait(t, fastReady)
	// This message was not in the original poll. It must complete while slow is blocked.
	f.records <- []message.Record{fastNext}
	wait(t, nextFastDone)
	releaseSlow()
	wait(t, slowDone)
}

func TestWorkerLimitAndPartitionOrder(t *testing.T) {
	f := newSchedulerFixture(t, 1)
	first, second, other := validRecord(t), validRecord(t), validRecord(t)
	first.Partition, second.Partition, other.Partition = 0, 0, 1
	first.Offset, second.Offset, other.Offset = 1, 2, 1
	finished := make(chan struct{})
	// With one worker a queued partition gets its turn before the first partition's next message.
	gomock.InOrder(
		f.creator.EXPECT().Execute(gomock.Any(), commandID(t, first), gomock.Any()).Return(false, nil),
		f.broker.EXPECT().Commit(gomock.Any(), first).Return(nil),
		f.creator.EXPECT().Execute(gomock.Any(), commandID(t, other), gomock.Any()).Return(false, nil),
		f.broker.EXPECT().Commit(gomock.Any(), other).Return(nil),
		f.creator.EXPECT().Execute(gomock.Any(), commandID(t, second), gomock.Any()).Return(false, nil),
		f.broker.EXPECT().Commit(gomock.Any(), second).DoAndReturn(func(context.Context, message.Record) error { close(finished); return nil }),
	)
	f.broker.EXPECT().Pause(gomock.Any()).Times(2)
	f.broker.EXPECT().Resume(gomock.Any()).Times(2)
	f.broker.EXPECT().Release().AnyTimes()
	f.records <- []message.Record{first, second, other}
	f.start(t)
	wait(t, finished)
}

func TestRebalanceFinishesCurrentAndRewindsQueuedMessages(t *testing.T) {
	f := newSchedulerFixture(t, 1)
	first, second, other := validRecord(t), validRecord(t), validRecord(t)
	first.Partition, second.Partition, other.Partition = 0, 0, 1
	first.Offset, second.Offset, other.Offset = 1, 2, 1
	started, release, rebalanced := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseCurrent := sync.OnceFunc(func() { close(release) })
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, first), gomock.Any()).DoAndReturn(func(ctx context.Context, _ uuid.UUID, _ trip.CreateParams) (bool, error) {
		close(started)
		select {
		case <-release:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	})
	commit := f.broker.EXPECT().Commit(gomock.Any(), first).Return(nil)
	f.broker.EXPECT().Pause(gomock.Any()).Times(2)
	secondRewind := f.broker.EXPECT().Rewind(second).After(commit)
	otherRewind := f.broker.EXPECT().Rewind(other).After(commit)
	f.broker.EXPECT().Resume(gomock.Any()).Times(2)
	f.broker.EXPECT().Release().Do(func() { close(rebalanced) }).After(secondRewind).After(otherRewind)
	f.broker.EXPECT().Release().AnyTimes().After(secondRewind).After(otherRewind)
	f.records <- []message.Record{first, second, other}
	f.start(t)
	t.Cleanup(releaseCurrent)
	wait(t, started)
	f.rebalance <- struct{}{}
	// Keep the current message blocked until the dispatcher has cancelled its poll.
	// No queued command is allowed to start while it waits for this message.
	wait(t, f.pollStopped)
	releaseCurrent()
	wait(t, rebalanced)
}

func TestCommitFailureRewindsBeforeResumingPartition(t *testing.T) {
	f := newSchedulerFixture(t, 1)
	first, second := validRecord(t), validRecord(t)
	first.Partition, second.Partition = 0, 0
	first.Offset, second.Offset = 1, 2
	resumed := make(chan struct{})
	f.creator.EXPECT().Execute(gomock.Any(), commandID(t, first), gomock.Any()).Return(false, nil)
	gomock.InOrder(
		f.broker.EXPECT().Pause(int32(0)),
		f.broker.EXPECT().Commit(gomock.Any(), first).Return(errors.New("commit unavailable")),
		f.broker.EXPECT().Rewind(first),
		f.broker.EXPECT().Resume(int32(0)).Do(func(int32) { close(resumed) }),
	)
	f.broker.EXPECT().Release().AnyTimes()
	f.records <- []message.Record{first, second}
	f.start(t)
	wait(t, resumed)
}
