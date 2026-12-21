package kafka

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type Config struct {
	DialAddress string
	Brokers     []string
	Topic       string
	Group       string
	Timeout     time.Duration
	BatchSize   int
}
type Client struct {
	client    *kgo.Client
	cfg       Config
	duration  metric.Float64Histogram
	mu        sync.Mutex
	high      map[int32]int64
	committed map[int32]int64
	rebalance chan struct{}
	retry     *resilience.Retry
}

func New(cfg Config, meter metric.Meter) (*Client, error) {
	if len(cfg.Brokers) == 0 || cfg.Timeout <= 0 || cfg.BatchSize <= 0 {
		return nil, errors.New("invalid Kafka configuration")
	}
	duration, err := meter.Float64Histogram("messaging.publish.duration", metric.WithUnit("s"))
	if err != nil {
		return nil, fmt.Errorf("publish duration metric: %w", err)
	}
	c := &Client{cfg: cfg, duration: duration, high: make(map[int32]int64), committed: make(map[int32]int64), rebalance: make(chan struct{}, 1)}
	forgotten := func(_ context.Context, _ *kgo.Client, partitions map[string][]int32) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, partition := range partitions[cfg.Topic] {
			delete(c.high, partition)
			delete(c.committed, partition)
		}
	}
	options := []kgo.Opt{
		kgo.SeedBrokers(cfg.Brokers...), kgo.ClientID("trip-service"), kgo.ConsumeTopics(cfg.Topic), kgo.ConsumerGroup(cfg.Group),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll(), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DialTimeout(cfg.Timeout), kgo.ProduceRequestTimeout(cfg.Timeout), kgo.RecordDeliveryTimeout(cfg.Timeout), kgo.RecordRetries(0), kgo.RequestRetries(0),
		kgo.OnPartitionsRevoked(forgotten), kgo.OnPartitionsLost(forgotten),
		kgo.OnPartitionsCallbackBlocked(func(context.Context, *kgo.Client) {
			select {
			case c.rebalance <- struct{}{}:
			default:
			}
		}),
	}
	if cfg.DialAddress != "" {
		options = append(options, kgo.Dialer(func(ctx context.Context, network, _ string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: cfg.Timeout}
			return dialer.DialContext(ctx, network, cfg.DialAddress)
		}))
	}
	client, err := kgo.NewClient(options...)
	if err != nil {
		return nil, fmt.Errorf("create Kafka client: %w", err)
	}
	c.client = client
	return c, nil
}

func (c *Client) Publish(ctx context.Context, record message.Record) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	if c.retry != nil {
		return c.retry.Do(ctx, "kafka_publish", func(ctx context.Context) error { return c.publish(ctx, record) }, func(err error) (bool, time.Duration) {
			var netErr net.Error
			return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr) || kerr.IsRetriable(err), -1
		})
	}
	return c.publish(ctx, record)
}

func (c *Client) SetRetry(retry resilience.Retry) { c.retry = &retry }

func (c *Client) publish(ctx context.Context, record message.Record) error {
	started := time.Now()
	defer func() {
		c.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attribute.String("messaging.destination.name", record.Topic)))
	}()
	value := &kgo.Record{Topic: record.Topic, Key: record.Key, Value: record.Value}
	for _, header := range record.Headers {
		value.Headers = append(value.Headers, kgo.RecordHeader{Key: header.Key, Value: header.Value})
	}
	if err := c.client.ProduceSync(ctx, value).FirstErr(); err != nil {
		return fmt.Errorf("publish Kafka record: %w", err)
	}
	return nil
}

func (c *Client) Poll(ctx context.Context) ([]message.Record, error) {
	fetches := c.client.PollRecords(ctx, c.cfg.BatchSize)
	records := make([]message.Record, 0, fetches.NumRecords())
	c.mu.Lock()
	fetches.EachTopic(func(topic kgo.FetchTopic) {
		for _, partition := range topic.Partitions {
			c.high[partition.Partition] = partition.HighWatermark
			if _, exists := c.committed[partition.Partition]; !exists && len(partition.Records) > 0 {
				c.committed[partition.Partition] = partition.Records[0].Offset
			}
			for _, value := range partition.Records {
				record := message.Record{Topic: value.Topic, Partition: value.Partition, Offset: value.Offset, Key: value.Key, Value: value.Value}
				for _, header := range value.Headers {
					record.Headers = append(record.Headers, message.Header{Key: header.Key, Value: header.Value})
				}
				records = append(records, record)
			}
		}
	})
	c.mu.Unlock()
	var result error
	for _, err := range fetches.Errors() {
		result = errors.Join(result, fmt.Errorf("fetch %s/%d: %w", err.Topic, err.Partition, err.Err))
	}
	return records, result
}

func (c *Client) Commit(ctx context.Context, record message.Record) error {
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	if err := c.client.CommitRecords(ctx, &kgo.Record{Topic: record.Topic, Partition: record.Partition, Offset: record.Offset}); err != nil {
		return err
	}
	c.mu.Lock()
	c.committed[record.Partition] = record.Offset + 1
	c.mu.Unlock()
	return nil
}

func (c *Client) Rewind(record message.Record) {
	c.client.SetOffsets(map[string]map[int32]kgo.EpochOffset{record.Topic: {record.Partition: {Epoch: -1, Offset: record.Offset}}})
}

func (c *Client) Pause(partition int32) {
	c.client.PauseFetchPartitions(map[string][]int32{c.cfg.Topic: {partition}})
}

func (c *Client) Resume(partition int32) {
	c.client.ResumeFetchPartitions(map[string][]int32{c.cfg.Topic: {partition}})
}
func (c *Client) RebalancePending() <-chan struct{} { return c.rebalance }
func (c *Client) Release()                          { c.client.AllowRebalance() }
func (c *Client) Lag() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	var lag int64
	for partition, high := range c.high {
		if offset, ok := c.committed[partition]; ok && high > offset {
			lag += high - offset
		}
	}
	return lag
}

func (c *Client) Close(ctx context.Context) error {
	c.client.AllowRebalance()
	err := c.client.LeaveGroupContext(ctx)
	c.client.Close()
	return err
}
