package resilience

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type Limiter struct {
	mu                 sync.Mutex
	rps, tokens, burst float64
	last               time.Time
	now                func() time.Time
	wait               func(context.Context, time.Duration) error
	counter            metric.Int64Counter
	logger             *slog.Logger
}

func NewLimiter(rps float64, burst int, counter metric.Int64Counter, logger *slog.Logger) *Limiter {
	return &Limiter{rps: rps, tokens: float64(burst), burst: float64(burst), now: time.Now, wait: Wait, counter: counter, logger: logger}
}

func (l *Limiter) Wait(ctx context.Context) error {
	throttled := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.mu.Lock()
		now := l.now()
		if !l.last.IsZero() {
			l.tokens += now.Sub(l.last).Seconds() * l.rps
			if l.tokens > l.burst {
				l.tokens = l.burst
			}
		}
		l.last = now
		if l.tokens >= 1 {
			l.tokens--
			l.mu.Unlock()
			l.record(ctx, "allowed")
			return nil
		}
		delay := time.Duration((1-l.tokens)/l.rps*float64(time.Second)) + time.Nanosecond
		l.mu.Unlock()
		if !throttled {
			throttled = true
			l.record(ctx, "throttled")
			if l.logger != nil {
				l.logger.WarnContext(ctx, "push rate limited")
			}
		}
		if err := l.wait(ctx, delay); err != nil {
			return err
		}
	}
}

func (l *Limiter) record(ctx context.Context, result string) {
	if l.counter != nil {
		l.counter.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", "push"), attribute.String("result", result)))
	}
}
