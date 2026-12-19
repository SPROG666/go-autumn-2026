package listpositions_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/listpositions"
)

func TestListPositions(t *testing.T) {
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
			value := []position.Position{{ID: 1, TripID: id}}
			uc.EXPECT().Execute(gomock.Any(), id).Return(value, test.err)
			handler := listpositions.New(uc)
			result, err := handler.ListPositions(context.Background(), &tripv1.ListPositionsRequest{TripId: id.String()})
			if status.Code(err) != test.code {
				t.Fatalf("code=%v err=%v", status.Code(err), err)
			}
			if err != nil {
				if strings.Contains(status.Convert(err).Message(), "private SQL") {
					t.Fatal("internal error leaked")
				}
				return
			}
			if len(result.Positions) != 1 || result.Positions[0].TripId != id.String() {
				t.Fatal(result)
			}
		})
	}
}

func TestListPositionsRejectsMissingRequest(t *testing.T) {
	ctrl := gomock.NewController(t)
	uc := NewMockusecase(ctrl)
	handler := listpositions.New(uc)
	_, err := handler.ListPositions(context.Background(), nil)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatal(err)
	}
}
