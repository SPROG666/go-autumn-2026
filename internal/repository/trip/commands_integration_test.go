//go:build integration

package trip_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	"github.com/SPROG666/go-autumn-2026/internal/infra/runtime"
	"github.com/SPROG666/go-autumn-2026/internal/infra/telemetry"
	commandrepo "github.com/SPROG666/go-autumn-2026/internal/repository/command"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/create"
)

func commandCreator(t *testing.T, f *databaseFixture) *create.CommandUsecase {
	t.Helper()
	observer, err := telemetry.NewTripObserver(slog.New(slog.NewJSONHandler(io.Discard, nil)), noop.NewMeterProvider().Meter("test"))
	if err != nil {
		t.Fatal(err)
	}
	inner := create.New(f.repo, f.history, f.tx, f.keys, runtime.Clock{}, runtime.IDs{}, observer)
	return create.NewCommand(inner, commandrepo.New(time.Second))
}

func TestCommandInboxSerializesConcurrentDuplicates(t *testing.T) {
	f := database(t)
	usecase := commandCreator(t, f)
	ctx := context.Background()
	id := uuid.New()
	params := trip.CreateParams{UserID: uuid.New(), DriverID: uuid.New(), Price: 10}
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			duplicate, err := usecase.Execute(ctx, id, params)
			if err != nil {
				t.Error(err)
				return
			}
			results <- duplicate
		})
	}
	wg.Wait()
	close(results)
	newCommands, duplicates := 0, 0
	for duplicate := range results {
		if duplicate {
			duplicates++
		} else {
			newCommands++
		}
	}
	if newCommands != 1 || duplicates != 7 {
		t.Fatal(newCommands, duplicates)
	}
	var count int
	if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM trips WHERE driver_id=$1", params.DriverID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	var tripID uuid.UUID
	if err := f.pool.QueryRow(ctx, "SELECT trip_id FROM processed_commands WHERE command_id=$1", id).Scan(&tripID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.repo.Get(ctx, tripID); err != nil {
		t.Fatal(err)
	}
	if _, err := usecase.Execute(ctx, uuid.New(), params); !errors.Is(err, trip.ErrDriverBusy) {
		t.Fatal(err)
	}
}

func TestCommandInboxFailureRollsBackTrip(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	usecase := commandCreator(t, f)
	if _, err := f.pool.Exec(ctx, `CREATE FUNCTION reject_command() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'inbox unavailable'; END $$; CREATE TRIGGER reject_command BEFORE INSERT ON processed_commands FOR EACH ROW EXECUTE FUNCTION reject_command()`); err != nil {
		t.Fatal(err)
	}
	_, err := usecase.Execute(ctx, uuid.New(), trip.CreateParams{UserID: uuid.New(), DriverID: uuid.New(), Price: 10})
	if err == nil {
		t.Fatal("expected inbox error")
	}
	for _, table := range []string{"trips", "trip_status_history", "processed_commands"} {
		var count int
		if err := f.pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil || count != 0 {
			t.Fatal(table, count, err)
		}
	}
}

func TestProcessedCommandsMigrationDownUp(t *testing.T) {
	f := database(t)
	ctx := context.Background()
	source, err := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "00006_create_processed_commands.sql"))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(source), "-- +goose Down", 2)
	if _, err := f.pool.Exec(ctx, parts[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, parts[0]); err != nil {
		t.Fatal(err)
	}
}
