package listpositions

import (
	"context"

	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/convert"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/domainerror"
)

func (h *Handler) ListPositions(ctx context.Context, request *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	id, err := convert.ID(request.GetTripId())
	if err != nil {
		return nil, domainerror.Map(err)
	}
	from, err := convert.Time(request.GetFrom())
	if err != nil {
		return nil, domainerror.Map(err)
	}
	to, err := convert.Time(request.GetTo())
	if err != nil {
		return nil, domainerror.Map(err)
	}
	if request.GetLimit() < 0 || !from.IsZero() && !to.IsZero() && from.After(to) {
		return nil, domainerror.Map(convert.Invalid("range", "invalid interval or limit"))
	}
	values, err := h.usecase.Execute(ctx, id)
	if err != nil {
		return nil, domainerror.Map(err)
	}
	result := &tripv1.ListPositionsResponse{Positions: make([]*tripv1.Position, 0, len(values))}
	for _, value := range values {
		if !from.IsZero() && value.RecordedAt.Before(from) || !to.IsZero() && value.RecordedAt.After(to) {
			continue
		}
		result.Positions = append(result.Positions, convert.Position(value))
		if request.GetLimit() > 0 && len(result.Positions) == int(request.GetLimit()) {
			break
		}
	}
	return result, nil
}
