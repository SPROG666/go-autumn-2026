//go:generate go tool mockgen -source contract.go -destination mocks_test.go -package create_test
package create

import (
	"context"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/http/response"
)

type usecase interface {
	Execute(ctx context.Context, params trip.CreateParams, key *uuid.UUID) (trip.Trip, bool, error)
}
type Handler struct {
	usecase  usecase
	response *response.Writer
}

func New(usecase usecase, writer *response.Writer) *Handler {
	return &Handler{usecase: usecase, response: writer}
}
