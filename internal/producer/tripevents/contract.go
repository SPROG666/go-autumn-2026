//go:generate go tool mockgen -source contract.go -destination mocks_test.go -package tripevents_test
package tripevents

import (
	"context"

	"github.com/SPROG666/go-autumn-2026/internal/message"
)

type writer interface {
	Publish(ctx context.Context, record message.Record) error
}
