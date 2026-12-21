package finish

import (
	"context"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type eventStore interface {
	Save(context.Context, trip.Trip) error
}
