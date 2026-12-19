package finish_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/finish"
)

func TestPublishFailureDoesNotFailCompletedTrip(t *testing.T) {
	ctrl := gomock.NewController(t)
	inner := NewMockfinisher(ctrl)
	publisher := NewMockpublisher(ctrl)
	ctx := context.Background()
	value := trip.Trip{ID: uuid.New(), Status: trip.StatusCompleted}
	gomock.InOrder(inner.EXPECT().Execute(ctx, value.ID).Return(value, nil), publisher.EXPECT().Completed(ctx, value).Return(errors.New("broker down")))
	got, err := finish.WithPublisher(inner, publisher).Execute(ctx, value.ID)
	if err != nil || got != value {
		t.Fatal(got, err)
	}
}

func TestFailedFinishDoesNotPublish(t *testing.T) {
	ctrl := gomock.NewController(t)
	inner := NewMockfinisher(ctrl)
	publisher := NewMockpublisher(ctrl)
	ctx := context.Background()
	id := uuid.New()
	inner.EXPECT().Execute(ctx, id).Return(trip.Trip{}, trip.ErrTripCompleted)
	_, err := finish.WithPublisher(inner, publisher).Execute(ctx, id)
	if !errors.Is(err, trip.ErrTripCompleted) {
		t.Fatal(err)
	}
}
