package command

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/SPROG666/go-autumn-2026/internal/infra/postgres/transaction"
)

type Repository struct{ timeout time.Duration }

func New(timeout time.Duration) *Repository { return &Repository{timeout: timeout} }

func (r *Repository) Find(ctx context.Context, id uuid.UUID) (uuid.UUID, bool, error) {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return uuid.Nil, false, errors.New("command lookup requires a transaction")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	// Serialize deliveries of the same command before creating a trip.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", id.String()); err != nil {
		return uuid.Nil, false, fmt.Errorf("lock command: %w", err)
	}
	var tripID uuid.UUID
	err := tx.QueryRow(ctx, "SELECT trip_id FROM processed_commands WHERE command_id = $1", id).Scan(&tripID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("find command: %w", err)
	}
	return tripID, true, nil
}

func (r *Repository) Save(ctx context.Context, commandID, tripID uuid.UUID) error {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return errors.New("command save requires a transaction")
	}
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	if _, err := tx.Exec(ctx, "INSERT INTO processed_commands (command_id, trip_id) VALUES ($1, $2)", commandID, tripID); err != nil {
		return fmt.Errorf("save command: %w", err)
	}
	return nil
}
