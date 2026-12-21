//go:generate go tool mockgen -source publishing_contract.go -destination publishing_mocks_test.go -package finish_test
package finish

import (
	"context"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type finisher interface {
	Execute(ctx context.Context, id uuid.UUID) (trip.Trip, error)
}
type publisher interface {
	Completed(ctx context.Context, value trip.Trip) error
}
