package finish

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type Usecase struct {
	trips    tripRepository
	history  historyRepository
	tx       txManager
	clock    clock
	observer observer
	events   eventStore
}

func (u *Usecase) WithOutbox(store eventStore) *Usecase {
	u.events = store
	return u
}

func New(trips tripRepository, history historyRepository, tx txManager, clock clock, observer observer) *Usecase {
	return &Usecase{trips: trips, history: history, tx: tx, clock: clock, observer: observer}
}

func (u *Usecase) Execute(ctx context.Context, id uuid.UUID) (trip.Trip, error) {
	var value trip.Trip
	err := u.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		value, err = u.trips.GetForUpdate(ctx, id)
		if err != nil {
			return fmt.Errorf("lock trip: %w", err)
		}
		from := value.Status
		if err := value.Finish(u.clock.Now()); err != nil {
			return err
		}
		if err := u.trips.Complete(ctx, id, *value.FinishedAt); err != nil {
			return fmt.Errorf("complete trip: %w", err)
		}
		if err := u.history.Add(ctx, id, &from, value.Status, *value.FinishedAt); err != nil {
			return fmt.Errorf("save completed status: %w", err)
		}
		if u.events != nil {
			if err := u.events.Save(ctx, value); err != nil {
				return fmt.Errorf("save completion event: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return trip.Trip{}, fmt.Errorf("finish trip transaction: %w", err)
	}
	u.observer.Completed(ctx, value.ID)
	return value, nil
}
