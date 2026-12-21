package create_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"

	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/create"
)

func TestCommandCreationAndDuplicate(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(map[bool]string{false: "new", true: "duplicate"}[duplicate], func(t *testing.T) {
			f := newFixture(t)
			inbox := NewMockcommandRepository(gomock.NewController(t))
			id := uuid.New()
			f.transaction(nil)
			inbox.EXPECT().Find(f.ctx, id).Return(uuid.Nil, duplicate, nil)
			if !duplicate {
				f.creation(nil, nil)
				inbox.EXPECT().Save(f.ctx, id, f.value.ID).Return(nil)
				f.observer.EXPECT().Created(f.ctx, f.value.ID)
			}
			usecase := create.New(f.repo, f.history, f.tx, f.keys, f.clock, f.ids, f.observer)
			got, err := create.NewCommand(usecase, inbox).Execute(f.ctx, id, f.params)
			if err != nil || got != duplicate {
				t.Fatal(got, err)
			}
		})
	}
}

func TestCommandDoesNotCountTripBeforeCommit(t *testing.T) {
	f := newFixture(t)
	inbox := NewMockcommandRepository(gomock.NewController(t))
	id := uuid.New()
	failure := errors.New("commit failed")
	f.transaction(failure)
	f.creation(nil, nil)
	inbox.EXPECT().Find(f.ctx, id).Return(uuid.Nil, false, nil)
	inbox.EXPECT().Save(f.ctx, id, f.value.ID).Return(nil)
	usecase := create.New(f.repo, f.history, f.tx, f.keys, f.clock, f.ids, f.observer)
	_, err := create.NewCommand(usecase, inbox).Execute(context.Background(), id, f.params)
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
}
