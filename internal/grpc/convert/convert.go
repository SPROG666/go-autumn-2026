package convert

import (
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
)

func Invalid(field, reason string) error { return &trip.ValidationError{Field: field, Reason: reason} }

func ID(text string) (uuid.UUID, error) {
	id, err := uuid.Parse(text)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, Invalid("trip_id", "must be a non-zero UUID")
	}
	return id, nil
}

func Timestamp(value time.Time) *timestamppb.Timestamp {
	if value.IsZero() {
		return nil
	}
	return timestamppb.New(value.UTC())
}

func Time(value *timestamppb.Timestamp) (time.Time, error) {
	if value == nil {
		return time.Time{}, nil
	}
	if err := value.CheckValid(); err != nil {
		return time.Time{}, Invalid("timestamp", "out of range")
	}
	return value.AsTime().UTC(), nil
}

func Trip(value trip.Trip) *tripv1.Trip {
	result := &tripv1.Trip{
		Id: value.ID.String(), UserId: value.UserID.String(), DriverId: value.DriverID.String(),
		StartPoint: &tripv1.Coordinates{Latitude: value.StartLatitude, Longitude: value.StartLongitude},
		EndPoint:   &tripv1.Coordinates{Latitude: value.EndLatitude, Longitude: value.EndLongitude},
		Price:      value.Price, StartedAt: Timestamp(value.StartedAt),
	}
	switch value.Status {
	case trip.StatusActive:
		result.Status = tripv1.TripStatus_TRIP_STATUS_ACTIVE
	case trip.StatusCompleted:
		result.Status = tripv1.TripStatus_TRIP_STATUS_COMPLETED
	}
	if value.FinishedAt != nil {
		result.FinishedAt = Timestamp(*value.FinishedAt)
	}
	if value.LastPositionAt != nil {
		result.LastPositionAt = Timestamp(*value.LastPositionAt)
	}
	return result
}

func Position(value position.Position) *tripv1.Position {
	return &tripv1.Position{Id: value.ID, TripId: value.TripID.String(), Coordinates: &tripv1.Coordinates{Latitude: value.Latitude, Longitude: value.Longitude}, RecordedAt: Timestamp(value.RecordedAt)}
}

func Create(value *tripv1.CreateTripRequest) (trip.CreateParams, error) {
	if value == nil || value.StartPoint == nil || value.EndPoint == nil {
		return trip.CreateParams{}, Invalid("request", "coordinates are required")
	}
	user, err := ID(value.UserId)
	if err != nil {
		return trip.CreateParams{}, Invalid("user_id", "must be a non-zero UUID")
	}
	driver, err := ID(value.DriverId)
	if err != nil {
		return trip.CreateParams{}, Invalid("driver_id", "must be a non-zero UUID")
	}
	return trip.CreateParams{
		UserID: user, DriverID: driver, StartLatitude: value.StartPoint.Latitude, StartLongitude: value.StartPoint.Longitude,
		EndLatitude: value.EndPoint.Latitude, EndLongitude: value.EndPoint.Longitude, Price: value.Price,
	}, nil
}

func Add(value *tripv1.AddPositionRequest) (position.Position, error) {
	if value == nil || value.Coordinates == nil || value.RecordedAt == nil {
		return position.Position{}, Invalid("request", "coordinates and recorded_at are required")
	}
	id, err := ID(value.TripId)
	if err != nil {
		return position.Position{}, err
	}
	at, err := Time(value.RecordedAt)
	if err != nil {
		return position.Position{}, err
	}
	return position.Position{TripID: id, Latitude: value.Coordinates.Latitude, Longitude: value.Coordinates.Longitude, RecordedAt: at}, nil
}
