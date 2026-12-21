package create

import (
	"context"

	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/convert"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/domainerror"
)

func (h *Handler) CreateTrip(ctx context.Context, request *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	params, err := convert.Create(request)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	value, _, err := h.usecase.Execute(ctx, params, nil)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	return convert.Trip(value), nil
}
