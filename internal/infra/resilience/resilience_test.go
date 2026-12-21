package resilience

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestBackoffAndJitter(t *testing.T) {
	b := Backoff{Initial: 100 * time.Millisecond, Max: 2 * time.Second, Multiplier: 2, Jitter: .2}
	for i, want := range []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, 1600 * time.Millisecond, 2 * time.Second} {
		if got := b.Delay(i, .5); got != want {
			t.Fatalf("attempt %d: %s != %s", i, got, want)
		}
		if lo, hi := b.Delay(i, 0), b.Delay(i, 1); lo > want || hi < want || hi > b.Max {
			t.Fatalf("jitter: %s %s %s", lo, want, hi)
		}
	}
}

func TestRetryClassificationAndCancellation(t *testing.T) {
	transient, permanent := errors.New("transient"), errors.New("permanent")
	var delays []time.Duration
	r := Retry{Backoff: Backoff{Initial: time.Second, Max: 5 * time.Second, Multiplier: 2}, Attempts: 3, Random: func() float64 { return .5 }, Wait: func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }}
	count := 0
	err := r.Do(context.Background(), "test", func(context.Context) error {
		count++
		if count < 3 {
			return transient
		}
		return nil
	}, func(err error) (bool, time.Duration) { return errors.Is(err, transient), -1 })
	if err != nil || count != 3 || len(delays) != 2 || delays[0] != time.Second || delays[1] != 2*time.Second {
		t.Fatal(count, delays, err)
	}
	count = 0
	err = r.Do(context.Background(), "test", func(context.Context) error { count++; return permanent }, func(error) (bool, time.Duration) { return false, 0 })
	if !errors.Is(err, permanent) || count != 1 {
		t.Fatal(count, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Wait(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRetryUsesServerDelay(t *testing.T) {
	var delays []time.Duration
	r := Retry{Backoff: Backoff{Initial: time.Second, Max: 5 * time.Second, Multiplier: 2}, Attempts: 2, Wait: func(_ context.Context, d time.Duration) error { delays = append(delays, d); return nil }}
	count := 0
	err := r.Do(context.Background(), "test", func(context.Context) error {
		count++
		if count == 1 {
			return errors.New("rate limited")
		}
		return nil
	}, func(error) (bool, time.Duration) { return true, 0 })
	if err != nil || len(delays) != 1 || delays[0] != 0 {
		t.Fatal(delays, err)
	}
}

func TestLimiterVirtualTimeAndBurst(t *testing.T) {
	l := NewLimiter(10, 3, nil, nil)
	now := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	l.wait = func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil }
	for range 3 {
		if err := l.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	start := now
	for range 10 {
		if err := l.Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if elapsed := now.Sub(start); elapsed < time.Second || elapsed > time.Second+time.Microsecond {
		t.Fatal(elapsed)
	}
}

func TestLimiterConcurrentBurst(t *testing.T) {
	const count = 100
	l := NewLimiter(10, count, nil, nil)
	l.now = func() time.Time { return time.Unix(0, 0) }
	l.wait = func(context.Context, time.Duration) error { return errors.New("unexpected wait within burst") }
	var wg sync.WaitGroup
	for range count {
		wg.Go(func() {
			if err := l.Wait(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	l.mu.Lock()
	remaining := l.tokens
	l.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("unexpected remaining tokens: %f", remaining)
	}
}
