package tripcommands

import (
	"context"

	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type pollBatch struct {
	records []message.Record
	err     error
}

type completion struct {
	partition int32
	err       error
}

type partitionBatch struct {
	records []message.Record
	next    int
}

// Only run accesses the scheduler's state. Workers report completion through a channel.
type scheduler struct {
	consumer   *Consumer
	partitions map[int32]*partitionBatch
	ready      []int32
	active     int
	completed  chan completion
}

func newScheduler(consumer *Consumer) *scheduler {
	return &scheduler{
		consumer: consumer, partitions: make(map[int32]*partitionBatch),
		completed: make(chan completion, consumer.cfg.Workers),
	}
}

// Keep at most one fetched batch per partition; busy partitions cannot fill the queue.
func (s *scheduler) add(records []message.Record) {
	for _, record := range records {
		batch, exists := s.partitions[record.Partition]
		if !exists {
			batch = &partitionBatch{}
			s.partitions[record.Partition] = batch
			s.ready = append(s.ready, record.Partition)
			s.consumer.broker.Pause(record.Partition)
		}
		batch.records = append(batch.records, record)
	}
}

func (s *scheduler) dispatch(ctx context.Context) {
	for s.active < s.consumer.cfg.Workers && len(s.ready) > 0 {
		partition := s.ready[0]
		s.ready = s.ready[1:]
		batch := s.partitions[partition]
		record := batch.records[batch.next]
		s.active++
		go func() {
			s.completed <- completion{partition: partition, err: s.consumer.Handle(ctx, record)}
		}()
	}
}

func (s *scheduler) finish(ctx context.Context, completed completion, reschedule bool) {
	s.active--
	batch := s.partitions[completed.partition]
	if completed.err == nil {
		batch.next++
	} else {
		record := batch.records[batch.next]
		s.consumer.logger.ErrorContext(ctx, "command acknowledgement failed; offset retained", "topic", record.Topic, "partition", record.Partition, "offset", record.Offset, "error", completed.err)
	}
	if !reschedule {
		return
	}
	if completed.err != nil || batch.next == len(batch.records) {
		s.release(completed.partition)
		return
	}
	// Give other ready partitions a turn before the next message in this partition.
	s.ready = append(s.ready, completed.partition)
}

func (s *scheduler) release(partition int32) {
	batch := s.partitions[partition]
	if batch.next < len(batch.records) {
		s.consumer.broker.Rewind(batch.records[batch.next])
	}
	s.consumer.broker.Resume(partition)
	delete(s.partitions, partition)
}

func (s *scheduler) drain(ctx context.Context) {
	for s.active > 0 {
		s.finish(ctx, <-s.completed, false)
	}
	for partition := range s.partitions {
		s.release(partition)
	}
	s.ready = nil
}

// A completion interrupts the outstanding poll, so rewind/resume and AllowRebalance
// always run between polls. A slow partition does not stop polls for other partitions.
func (c *Consumer) poll(ctx context.Context, completed <-chan completion) (pollBatch, *completion, bool) {
	pollCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	polled := make(chan pollBatch, 1)
	go func() {
		records, err := c.broker.Poll(pollCtx)
		polled <- pollBatch{records: records, err: err}
	}()
	var result *completion
	var rebalance bool
	select {
	case batch := <-polled:
		return batch, nil, false
	case value := <-completed:
		result = &value
	case <-c.broker.RebalancePending():
		rebalance = true
	case <-ctx.Done():
	}
	cancel()
	return <-polled, result, rebalance
}
