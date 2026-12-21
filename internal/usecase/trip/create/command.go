package create

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type CommandUsecase struct {
	create *Usecase
	inbox  commandRepository
}

func NewCommand(create *Usecase, inbox commandRepository) *CommandUsecase {
	return &CommandUsecase{create: create, inbox: inbox}
}

func (u *CommandUsecase) Execute(ctx context.Context, commandID uuid.UUID, params trip.CreateParams) (bool, error) {
	if commandID == uuid.Nil {
		return false, &trip.ValidationError{Field: "command_id", Reason: "must be a non-zero UUID"}
	}
	if err := params.Validate(); err != nil {
		return false, fmt.Errorf("validate command trip: %w", err)
	}
	var duplicate bool
	var value trip.Trip
	err := u.create.tx.Do(ctx, func(ctx context.Context) error {
		_, exists, err := u.inbox.Find(ctx, commandID)
		if err != nil {
			return err
		}
		if exists {
			duplicate = true
			return nil
		}
		value, err = u.create.create(ctx, params)
		if err != nil {
			return err
		}
		return u.inbox.Save(ctx, commandID, value.ID)
	})
	if err != nil {
		return false, fmt.Errorf("create command trip transaction: %w", err)
	}
	if !duplicate {
		u.create.observer.Created(ctx, value.ID)
	}
	return duplicate, nil
}
