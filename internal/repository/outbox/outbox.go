package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/infra/postgres/transaction"
	"github.com/SPROG666/go-autumn-2026/internal/producer/tripevents"
)

type Event struct {
	ID       uuid.UUID
	TripID   uuid.UUID
	Type     string
	Payload  []byte
	Attempts int
}

type Repository struct {
	pool    *pgxpool.Pool
	timeout time.Duration
}

func New(pool *pgxpool.Pool, timeout time.Duration) *Repository {
	return &Repository{pool: pool, timeout: timeout}
}

func (r *Repository) Save(ctx context.Context, value trip.Trip) error {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return errors.New("outbox insert requires a transaction")
	}
	if value.FinishedAt == nil {
		return errors.New("completed trip has no finished_at")
	}
	id, err := uuid.NewRandom()
	if err != nil {
		return err
	}
	body, err := json.Marshal(tripevents.CompletedEvent{EventID: id, EventType: tripevents.EventType, TripID: value.ID, UserID: value.UserID, DriverID: value.DriverID, Price: value.Price, StartedAt: value.StartedAt.UTC(), FinishedAt: value.FinishedAt.UTC(), OccurredAt: time.Now().UTC()})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO outbox_events (id, aggregate_type, aggregate_id, event_type, payload) VALUES ($1, 'trip', $2, $3, $4)`, id, value.ID, tripevents.EventType, body)
	return err
}

// Select only the oldest unpublished event for each aggregate, even when an
// earlier event is delayed or locked by another publisher.
func (r *Repository) LockBatch(ctx context.Context, limit int) ([]Event, error) {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return nil, errors.New("outbox select requires a transaction")
	}
	rows, err := tx.Query(ctx, `SELECT e.id, e.aggregate_id, e.event_type, e.payload, e.attempts
FROM outbox_events e
WHERE e.published_at IS NULL AND e.next_attempt_at <= now()
AND NOT EXISTS (SELECT 1 FROM outbox_events earlier WHERE earlier.aggregate_type=e.aggregate_type AND earlier.aggregate_id=e.aggregate_id AND earlier.published_at IS NULL AND (earlier.created_at, earlier.id) < (e.created_at, e.id))
ORDER BY e.created_at, e.id FOR UPDATE OF e SKIP LOCKED LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TripID, &e.Type, &e.Payload, &e.Attempts); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (r *Repository) Published(ctx context.Context, id uuid.UUID) error {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return errors.New("outbox update requires a transaction")
	}
	_, err := tx.Exec(ctx, `UPDATE outbox_events SET published_at=clock_timestamp(), last_error=NULL WHERE id=$1`, id)
	return err
}

func (r *Repository) Failed(ctx context.Context, id uuid.UUID, cause error, delay time.Duration) error {
	tx, ok := transaction.Current(ctx)
	if !ok {
		return errors.New("outbox update requires a transaction")
	}
	// The transaction started before the broker call. Count backoff from failure.
	_, err := tx.Exec(ctx, `UPDATE outbox_events SET attempts=attempts+1, last_error=$2, next_attempt_at=clock_timestamp()+$3::interval WHERE id=$1`, id, cause.Error(), fmt.Sprintf("%f seconds", delay.Seconds()))
	return err
}

func (r *Repository) Stats(ctx context.Context) (int64, float64, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	var count int64
	var age float64
	err := r.pool.QueryRow(ctx, `SELECT count(*), COALESCE(EXTRACT(EPOCH FROM (now()-min(created_at))), 0) FROM outbox_events WHERE published_at IS NULL`).Scan(&count, &age)
	return count, age, err
}
