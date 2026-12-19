package resilience

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"math/rand/v2"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

type Backoff struct {
	Initial    time.Duration
	Max        time.Duration
	Multiplier float64
	Jitter     float64
}

// Delay uses attempt zero for the first retry and random in [0, 1].
func (b Backoff) Delay(attempt int, random float64) time.Duration {
	delay := math.Min(float64(b.Max), float64(b.Initial)*math.Pow(b.Multiplier, float64(attempt)))
	delay *= 1 + b.Jitter*(2*random-1)
	return time.Duration(math.Min(float64(b.Max), math.Max(0, delay)))
}

type Retry struct {
	Backoff  Backoff
	Attempts int
	Counter  metric.Int64Counter
	Logger   *slog.Logger
	Wait     func(context.Context, time.Duration) error
	Random   func() float64
}

func Wait(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Classify returns whether the error is transient and an optional server delay.
func (r Retry) Do(ctx context.Context, operation string, call func(context.Context) error, classify func(error) (bool, time.Duration)) error {
	wait, random := r.Wait, r.Random
	if wait == nil {
		wait = Wait
	}
	if random == nil {
		random = rand.Float64
	}
	for attempt := 0; attempt < r.Attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := call(ctx)
		if err == nil {
			r.record(ctx, operation, "success")
			return nil
		}
		if ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		transient, after := classify(err)
		if !transient {
			return err
		}
		if attempt+1 == r.Attempts {
			r.record(ctx, operation, "exhausted")
			return err
		}
		delay := r.Backoff.Delay(attempt, random())
		if after >= 0 {
			delay = after
		}
		r.record(ctx, operation, "retry")
		if r.Logger != nil {
			r.Logger.WarnContext(ctx, "retrying outgoing call", "operation", operation, "delay", delay, "error", err)
		}
		if err := wait(ctx, delay); err != nil {
			return err
		}
	}
	return nil
}

func (r Retry) record(ctx context.Context, operation, outcome string) {
	if r.Counter != nil {
		r.Counter.Add(ctx, 1, metric.WithAttributes(attribute.String("operation", operation), attribute.String("outcome", outcome)))
	}
}
