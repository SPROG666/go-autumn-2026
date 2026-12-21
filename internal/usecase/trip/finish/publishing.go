package finish

import (
	"context"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type PublishingUsecase struct {
	finish    finisher
	publisher publisher
}

func WithPublisher(finish finisher, publisher publisher) *PublishingUsecase {
	return &PublishingUsecase{finish: finish, publisher: publisher}
}

func (u *PublishingUsecase) Execute(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	value, err := u.finish.Execute(ctx, id)
	if err != nil {
		return trip.Trip{}, err
	}
	// The publisher records failures. A committed trip must remain successful.
	_ = u.publisher.Completed(ctx, value)
	return value, nil
}
