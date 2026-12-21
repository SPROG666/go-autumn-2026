package addposition_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/addposition"
)

func TestAddPosition(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code codes.Code
	}{
		{"ok", nil, codes.OK},
		{"validation", &trip.ValidationError{Field: "price", Reason: "negative"}, codes.InvalidArgument},
		{"missing", trip.ErrTripNotFound, codes.NotFound},
		{"completed", trip.ErrTripCompleted, codes.FailedPrecondition},
		{"busy", trip.ErrDriverBusy, codes.AlreadyExists},
		{"internal", errors.New("private SQL details"), codes.Internal},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrl := gomock.NewController(t)
			uc := NewMockusecase(ctrl)
			id := uuid.New()
			value := position.Position{ID: 1, TripID: id, RecordedAt: time.Unix(100, 0)}
			queue := NewMockcanceller(ctrl)
			uc.EXPECT().Execute(gomock.Any(), gomock.Any()).Return(value, test.err)
			if test.err == nil {
				queue.EXPECT().Cancel(id)
			}
			handler := addposition.New(uc, queue)
			result, err := handler.AddPosition(context.Background(), &tripv1.AddPositionRequest{TripId: id.String(), Coordinates: &tripv1.Coordinates{}, RecordedAt: timestamppb.New(time.Unix(100, 0))})
			if status.Code(err) != test.code {
				t.Fatalf("code=%v err=%v", status.Code(err), err)
			}
			if err != nil {
				if strings.Contains(status.Convert(err).Message(), "private SQL") {
					t.Fatal("internal error leaked")
				}
				return
			}
			if result.GetTripId() != id.String() || result.GetId() != 1 {
				t.Fatal(result)
			}
		})
	}
}

func TestAddPositionRejectsMissingRequest(t *testing.T) {
	ctrl := gomock.NewController(t)
	uc := NewMockusecase(ctrl)
	queue := NewMockcanceller(ctrl)
	handler := addposition.New(uc, queue)
	_, err := handler.AddPosition(context.Background(), nil)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
}
