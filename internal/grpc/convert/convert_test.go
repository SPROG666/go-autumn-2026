package convert_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/domain/trip"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/convert"
)

func TestTimestampConversion(t *testing.T) {
	for _, value := range []time.Time{{}, time.Date(2026, 1, 1, 12, 30, 0, 123, time.FixedZone("test", 3600))} {
		encoded := convert.Timestamp(value)
		decoded, err := convert.Time(encoded)
		if err != nil || !decoded.Equal(value) {
			t.Fatalf("time=%v decoded=%v err=%v", value, decoded, err)
		}
		if value.IsZero() && encoded != nil {
			t.Fatal("zero time must be absent")
		}
	}
	if _, err := convert.Time(&timestamppb.Timestamp{Seconds: 253402300800}); err == nil {
		t.Fatal("invalid timestamp accepted")
	}
}

func TestRequestAndResponseConversion(t *testing.T) {
	id := uuid.New()
	at := time.Unix(100, 123).UTC()
	req := &tripv1.CreateTripRequest{UserId: id.String(), DriverId: id.String(), StartPoint: &tripv1.Coordinates{Latitude: 1, Longitude: 2}, EndPoint: &tripv1.Coordinates{Latitude: 3, Longitude: 4}, Price: 5}
	params, err := convert.Create(req)
	if err != nil || params.UserID != id || params.DriverID != id || params.StartLatitude != 1 || params.EndLongitude != 4 || params.Price != 5 {
		t.Fatal(params, err)
	}
	for _, state := range []string{trip.StatusActive, trip.StatusCompleted, "unknown"} {
		value := trip.Trip{ID: id, UserID: params.UserID, DriverID: params.DriverID, Status: state, StartedAt: at, FinishedAt: &at, LastPositionAt: &at, StartLatitude: 1, EndLongitude: 4, Price: 5}
		result := convert.Trip(value)
		if result.Id != id.String() || !result.StartedAt.AsTime().Equal(at) || result.FinishedAt == nil || result.LastPositionAt == nil || result.StartPoint.Latitude != 1 || result.EndPoint.Longitude != 4 || result.Price != 5 {
			t.Fatal(result)
		}
		want := map[string]tripv1.TripStatus{trip.StatusActive: tripv1.TripStatus_TRIP_STATUS_ACTIVE, trip.StatusCompleted: tripv1.TripStatus_TRIP_STATUS_COMPLETED}[state]
		if result.Status != want {
			t.Fatal(result.Status)
		}
	}
	empty := convert.Trip(trip.Trip{})
	if empty.StartedAt != nil || empty.FinishedAt != nil || empty.LastPositionAt != nil {
		t.Fatal(empty)
	}
	input := &tripv1.AddPositionRequest{TripId: id.String(), Coordinates: &tripv1.Coordinates{Latitude: 1, Longitude: 2}, RecordedAt: timestamppb.New(at)}
	point, err := convert.Add(input)
	if err != nil || point.TripID != id || point.Latitude != 1 || !point.RecordedAt.Equal(at) {
		t.Fatal(point, err)
	}
	output := convert.Position(position.Position{ID: 9, TripID: id, Latitude: 1, Longitude: 2, RecordedAt: at})
	if output.Id != 9 || output.Coordinates.Longitude != 2 || !output.RecordedAt.AsTime().Equal(at) {
		t.Fatal(output)
	}
}

func TestInvalidRequests(t *testing.T) {
	if _, err := convert.Create(nil); err == nil {
		t.Fatal("nil create accepted")
	}
	if _, err := convert.Add(nil); err == nil {
		t.Fatal("nil position accepted")
	}
	for _, id := range []string{"", "invalid", uuid.Nil.String()} {
		if _, err := convert.ID(id); err == nil {
			t.Fatal("invalid UUID accepted")
		}
	}
}
