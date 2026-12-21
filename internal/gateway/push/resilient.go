//go:generate go tool mockgen -source resilient.go -destination resilient_mocks_test.go -package push -mock_names sender=MockSender
package push

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
)

type sender interface {
	RequestPosition(context.Context, position.StaleTrip) error
	Close()
}

type Resilient struct {
	inner   sender
	retry   resilience.Retry
	limiter *resilience.Limiter
}

func WithResilience(inner sender, retry resilience.Retry, limiter *resilience.Limiter) *Resilient {
	return &Resilient{inner: inner, retry: retry, limiter: limiter}
}

func (g *Resilient) RequestPosition(ctx context.Context, trip position.StaleTrip) error {
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, requestIDKey{}, id)
	return g.retry.Do(ctx, "push", func(ctx context.Context) error {
		if err := g.limiter.Wait(ctx); err != nil {
			return err
		}
		return g.inner.RequestPosition(ctx, trip)
	}, classify)
}

type requestIDKey struct{}

func requestID(ctx context.Context) (uuid.UUID, error) {
	if id, ok := ctx.Value(requestIDKey{}).(uuid.UUID); ok {
		return id, nil
	}
	return uuid.NewRandom()
}

func (g *Resilient) Close() { g.inner.Close() }

func classify(err error) (bool, time.Duration) {
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		delay := time.Duration(-1)
		if httpErr.StatusCode == http.StatusTooManyRequests && httpErr.HasRetryAfter {
			delay = httpErr.RetryAfter
		}
		return httpErr.StatusCode == http.StatusTooManyRequests || httpErr.StatusCode >= 500, delay
	}
	var rpcErr *RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == codes.Unavailable || rpcErr.Code == codes.ResourceExhausted || rpcErr.Code == codes.DeadlineExceeded, -1
	}
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &netErr), -1
}

func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(value); err == nil {
		if at.After(now) {
			return at.Sub(now), true
		}
		return 0, true
	}
	return 0, false
}
