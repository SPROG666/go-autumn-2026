//go:generate go tool mockgen -source contract.go -destination mocks_test.go -package tripcommands_test
package tripcommands

import (
	"context"

	"github.com/google/uuid"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type creator interface {
	Execute(context.Context, uuid.UUID, trip.CreateParams) (bool, error)
}
type broker interface {
	Poll(context.Context) ([]message.Record, error)
	Publish(context.Context, message.Record) error
	Commit(context.Context, message.Record) error
	Pause(int32)
	Resume(int32)
	Rewind(message.Record)
	RebalancePending() <-chan struct{}
	Release()
	Lag() int64
}
