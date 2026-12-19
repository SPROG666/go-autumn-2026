package tripcommands

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type Config struct {
	DLQTopic string
	Workers  int
	Timeout  time.Duration
}
type Consumer struct {
	cfg      Config
	broker   broker
	creator  creator
	logger   *slog.Logger
	consumed metric.Int64Counter
	lag      metric.Int64Gauge
	stop     context.CancelFunc
	abort    context.CancelFunc
	done     chan struct{}
}

func New(cfg Config, broker broker, creator creator, logger *slog.Logger, meter metric.Meter) (*Consumer, error) {
	if cfg.Workers <= 0 || cfg.Timeout <= 0 || cfg.DLQTopic == "" {
		return nil, errors.New("invalid consumer configuration")
	}
	consumed, err := meter.Int64Counter("tripgo.commands.consumed")
	if err != nil {
		return nil, fmt.Errorf("command consumed metric: %w", err)
	}
	lag, err := meter.Int64Gauge("tripgo.consumer.lag")
	if err != nil {
		return nil, fmt.Errorf("consumer lag metric: %w", err)
	}
	return &Consumer{cfg: cfg, broker: broker, creator: creator, logger: logger, consumed: consumed, lag: lag, done: make(chan struct{})}, nil
}

func (c *Consumer) resultAttributes(result string) metric.MeasurementOption {
	return metric.WithAttributes(attribute.String("result", result))
}

func (c *Consumer) Start(ctx context.Context) {
	fetchCtx, stop := context.WithCancel(ctx)
	jobCtx, abort := context.WithCancel(context.WithoutCancel(ctx))
	c.stop, c.abort = stop, abort
	go c.run(fetchCtx, jobCtx)
}

func (c *Consumer) run(fetchCtx, jobCtx context.Context) {
	defer close(c.done)
	defer c.abort()
	scheduler := newScheduler(c)
	for fetchCtx.Err() == nil {
		scheduler.dispatch(jobCtx)
		batch, completed, rebalance := c.poll(fetchCtx, scheduler.completed)
		if batch.err != nil && !errors.Is(batch.err, context.Canceled) && fetchCtx.Err() == nil {
			c.logger.WarnContext(jobCtx, "command poll failed", "error", batch.err)
		}
		scheduler.add(batch.records)
		if completed != nil {
			scheduler.finish(jobCtx, *completed, !rebalance && fetchCtx.Err() == nil)
		}
		if rebalance || fetchCtx.Err() != nil {
			// Poll has stopped. Finish only current messages before releasing ownership.
			scheduler.drain(jobCtx)
		}
		if len(scheduler.partitions) == 0 {
			c.broker.Release()
		}
		c.lag.Record(jobCtx, c.broker.Lag())
	}
	scheduler.drain(jobCtx)
	c.broker.Release()
}

func (c *Consumer) Stop(ctx context.Context) error {
	if c.stop == nil {
		return nil
	}
	c.stop()
	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		c.abort()
		<-c.done
		return fmt.Errorf("consumer shutdown: %w", ctx.Err())
	}
}

func (c *Consumer) deadLetter(ctx context.Context, source message.Record, reason string, cause error) error {
	// DLQ publication gets a fresh timeout even if processing used up its deadline.
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	headers := append([]message.Header(nil), source.Headers...)
	headers = append(headers, []message.Header{
		{Key: "dlq.reason", Value: []byte(reason)},
		{Key: "dlq.error", Value: []byte(cause.Error())},
		{Key: "dlq.original_topic", Value: []byte(source.Topic)},
		{Key: "dlq.original_partition", Value: []byte(strconv.Itoa(int(source.Partition)))},
		{Key: "dlq.original_offset", Value: []byte(strconv.FormatInt(source.Offset, 10))},
		{Key: "dlq.occurred_at", Value: []byte(time.Now().UTC().Format(time.RFC3339Nano))},
	}...)
	return c.broker.Publish(ctx, message.Record{Topic: c.cfg.DLQTopic, Key: source.Key, Value: source.Value, Headers: headers})
}
