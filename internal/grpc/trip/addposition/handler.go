package addposition

import (
	"context"

	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/convert"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/domainerror"
)

func (h *Handler) AddPosition(ctx context.Context, request *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	params, err := convert.Add(request)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	value, err := h.usecase.Execute(ctx, params)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	h.queue.Cancel(value.TripID)
	return convert.Position(value), nil
}
