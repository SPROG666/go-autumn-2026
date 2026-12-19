//go:generate go tool mockgen -source contract.go -destination mocks_test.go -package addposition_test
package addposition

import (
	"context"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
)

type usecase interface {
	Execute(context.Context, position.Position) (position.Position, error)
}
type (
	canceller interface{ Cancel(uuid.UUID) }
	Handler   struct {
		usecase usecase
		queue   canceller
	}
)

func New(usecase usecase, queue canceller) *Handler { return &Handler{usecase: usecase, queue: queue} }
