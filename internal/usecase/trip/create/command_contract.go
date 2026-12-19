//go:generate go tool mockgen -source command_contract.go -destination command_mocks_test.go -package create_test
package create

import (
	"context"

	"github.com/google/uuid"
)

type commandRepository interface {
	Find(ctx context.Context, id uuid.UUID) (uuid.UUID, bool, error)
	Save(ctx context.Context, commandID, tripID uuid.UUID) error
}
