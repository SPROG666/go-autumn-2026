package domainerror

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
)

type mappedError struct {
	cause  error
	status *status.Status
}

func (e *mappedError) Error() string              { return e.cause.Error() }
func (e *mappedError) GRPCStatus() *status.Status { return e.status }

func Map(err error) error {
	if err == nil {
		return nil
	}
	var validation *trip.ValidationError
	code, text := codes.Internal, "internal server error"
	switch {
	case errors.As(err, &validation):
		code, text = codes.InvalidArgument, validation.Error()
	case errors.Is(err, trip.ErrTripNotFound):
		code, text = codes.NotFound, "trip not found"
	case errors.Is(err, trip.ErrTripCompleted):
		code, text = codes.FailedPrecondition, "trip already completed"
	case errors.Is(err, trip.ErrDriverBusy), errors.Is(err, trip.ErrIdempotencyConflict):
		code, text = codes.AlreadyExists, "trip conflict"
	case errors.Is(err, context.Canceled):
		code, text = codes.Canceled, "request cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		code, text = codes.DeadlineExceeded, "request deadline exceeded"
	}
	return &mappedError{cause: err, status: status.New(code, text)}
}
