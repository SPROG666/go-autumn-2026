package push

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
)

func TestRetriesReuseRequestID(t *testing.T) {
	sender := NewMockSender(gomock.NewController(t))
	var ids []string
	sender.EXPECT().RequestPosition(gomock.Any(), position.StaleTrip{}).Times(2).DoAndReturn(
		func(ctx context.Context, _ position.StaleTrip) error {
			id, err := requestID(ctx)
			if err != nil {
				return err
			}
			ids = append(ids, id.String())
			if len(ids) == 1 {
				return &HTTPError{StatusCode: 503}
			}
			return nil
		})
	retry := resilience.Retry{Backoff: resilience.Backoff{Initial: time.Second, Max: time.Second, Multiplier: 2}, Attempts: 2, Wait: func(context.Context, time.Duration) error { return nil }}
	gateway := WithResilience(sender, retry, resilience.NewLimiter(10, 2, nil, nil))
	if err := gateway.RequestPosition(context.Background(), position.StaleTrip{}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatal(ids)
	}
}

func TestRetryablePushErrors(t *testing.T) {
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{&HTTPError{StatusCode: 400}, false},
		{&HTTPError{StatusCode: 429}, true},
		{&HTTPError{StatusCode: 503}, true},
		{&RPCError{Code: codes.InvalidArgument, Err: errors.New("bad")}, false},
		{&RPCError{Code: codes.Unavailable, Err: errors.New("unavailable")}, true},
	} {
		got, _ := classify(tc.err)
		if got != tc.retry {
			t.Fatal(tc.err, got)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if got, ok := parseRetryAfter("3", now); !ok || got != 3*time.Second {
		t.Fatal(got)
	}
	if got, ok := parseRetryAfter(now.Add(5*time.Second).Format(http.TimeFormat), now); !ok || got != 5*time.Second {
		t.Fatal(got)
	}
}
