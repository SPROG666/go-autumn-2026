package finish

import (
	"context"

	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/convert"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/domainerror"
)

func (h *Handler) FinishTrip(ctx context.Context, request *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	id, err := convert.ID(request.GetTripId())
	if err != nil {
		return nil, domainerror.Map(err)
	}
	value, err := h.usecase.Execute(ctx, id)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	return convert.Trip(value), nil
}
