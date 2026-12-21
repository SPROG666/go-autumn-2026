package grpc

import (
	"context"

	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/addposition"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/create"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/finish"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/get"
	"github.com/SPROG666/go-autumn-2026/internal/grpc/trip/listpositions"
)

type Server struct {
	tripv1.UnimplementedTripServiceServer
	create *create.Handler
	get    *get.Handler
	finish *finish.Handler
	add    *addposition.Handler
	list   *listpositions.Handler
}

func New(create *create.Handler, get *get.Handler, finish *finish.Handler, add *addposition.Handler, list *listpositions.Handler) *Server {
	return &Server{create: create, get: get, finish: finish, add: add, list: list}
}

func (s *Server) CreateTrip(ctx context.Context, r *tripv1.CreateTripRequest) (*tripv1.Trip, error) {
	return s.create.CreateTrip(ctx, r)
}

func (s *Server) GetTrip(ctx context.Context, r *tripv1.GetTripRequest) (*tripv1.Trip, error) {
	return s.get.GetTrip(ctx, r)
}

func (s *Server) FinishTrip(ctx context.Context, r *tripv1.FinishTripRequest) (*tripv1.Trip, error) {
	return s.finish.FinishTrip(ctx, r)
}

func (s *Server) AddPosition(ctx context.Context, r *tripv1.AddPositionRequest) (*tripv1.Position, error) {
	return s.add.AddPosition(ctx, r)
}

func (s *Server) ListPositions(ctx context.Context, r *tripv1.ListPositionsRequest) (*tripv1.ListPositionsResponse, error) {
	return s.list.ListPositions(ctx, r)
}
