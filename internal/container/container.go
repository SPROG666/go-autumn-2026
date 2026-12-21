package container

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthv1 "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	"github.com/SPROG666/go-autumn-2026/internal/config"
	"github.com/SPROG666/go-autumn-2026/internal/consumer/tripcommands"
	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
	"github.com/SPROG666/go-autumn-2026/internal/gateway/push"
	tripv1 "github.com/SPROG666/go-autumn-2026/internal/generated/trip/v1"
	grpctransport "github.com/SPROG666/go-autumn-2026/internal/grpc"
	grpcmiddleware "github.com/SPROG666/go-autumn-2026/internal/grpc/middleware"
	grpcadd "github.com/SPROG666/go-autumn-2026/internal/grpc/trip/addposition"
	grpccreate "github.com/SPROG666/go-autumn-2026/internal/grpc/trip/create"
	grpcfinish "github.com/SPROG666/go-autumn-2026/internal/grpc/trip/finish"
	grpcget "github.com/SPROG666/go-autumn-2026/internal/grpc/trip/get"
	grpclist "github.com/SPROG666/go-autumn-2026/internal/grpc/trip/listpositions"
	httptransport "github.com/SPROG666/go-autumn-2026/internal/http"
	"github.com/SPROG666/go-autumn-2026/internal/http/middleware"
	positionlist "github.com/SPROG666/go-autumn-2026/internal/http/position/list"
	positionsave "github.com/SPROG666/go-autumn-2026/internal/http/position/save"
	"github.com/SPROG666/go-autumn-2026/internal/http/response"
	createhandler "github.com/SPROG666/go-autumn-2026/internal/http/trip/create"
	finishhandler "github.com/SPROG666/go-autumn-2026/internal/http/trip/finish"
	gethandler "github.com/SPROG666/go-autumn-2026/internal/http/trip/get"
	"github.com/SPROG666/go-autumn-2026/internal/infra/kafka"
	"github.com/SPROG666/go-autumn-2026/internal/infra/postgres"
	"github.com/SPROG666/go-autumn-2026/internal/infra/postgres/transaction"
	"github.com/SPROG666/go-autumn-2026/internal/infra/resilience"
	"github.com/SPROG666/go-autumn-2026/internal/infra/runtime"
	"github.com/SPROG666/go-autumn-2026/internal/infra/telemetry"
	commandrepo "github.com/SPROG666/go-autumn-2026/internal/repository/command"
	outboxrepo "github.com/SPROG666/go-autumn-2026/internal/repository/outbox"
	positionrepo "github.com/SPROG666/go-autumn-2026/internal/repository/position"
	"github.com/SPROG666/go-autumn-2026/internal/repository/trip"
	listpositions "github.com/SPROG666/go-autumn-2026/internal/usecase/position/list"
	saveposition "github.com/SPROG666/go-autumn-2026/internal/usecase/position/save"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/create"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/finish"
	"github.com/SPROG666/go-autumn-2026/internal/usecase/trip/get"
	outboxworker "github.com/SPROG666/go-autumn-2026/internal/worker/outbox"
	"github.com/SPROG666/go-autumn-2026/internal/worker/positions"
)

type App struct {
	Server    *http.Server
	Logger    *slog.Logger
	pool      *pgxpool.Pool
	telemetry *telemetry.Providers
	positions *positions.Pool
	push      interface {
		RequestPosition(context.Context, position.StaleTrip) error
		Close()
	}
	GRPC     *grpc.Server
	health   *health.Server
	consumer *tripcommands.Consumer
	broker   *kafka.Client
	outbox   *outboxworker.Worker
	cfg      config.Config
}

func New(ctx context.Context, cfg config.Config) (_ *App, err error) {
	logger := telemetry.NewLogger(os.Stdout, cfg.LogLevel, cfg.OTelServiceName)
	providers, err := telemetry.New(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}
	app := &App{Logger: logger, cfg: cfg, telemetry: providers}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cfg.ShutdownTimeout)
			defer cancel()
			err = errors.Join(err, app.Close(cleanup))
		}
	}()
	tracer, err := postgres.NewTracer(providers.Traces, providers.Metrics)
	if err != nil {
		return nil, err
	}
	poolConfig, err := postgres.PoolConfig(cfg, tracer)
	if err != nil {
		return nil, err
	}
	app.pool, err = pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return nil, fmt.Errorf("create PostgreSQL pool: %w", err)
	}
	ping, cancel := context.WithTimeout(ctx, cfg.DatabaseQueryTimeout)
	defer cancel()
	if err := app.pool.Ping(ping); err != nil {
		return nil, fmt.Errorf("ping PostgreSQL at startup: %w", err)
	}

	repo := trip.NewRepository(app.pool, cfg.DatabaseQueryTimeout)
	history := trip.NewHistoryRepository(app.pool, cfg.DatabaseQueryTimeout)
	keys := trip.NewIdempotencyRepository(app.pool, cfg.DatabaseQueryTimeout, cfg.IdempotencyTTL)
	tx := transaction.NewTransactionManager(app.pool, cfg.DatabaseQueryTimeout)
	meter := providers.Metrics.Meter("trip-service")
	observer, err := telemetry.NewTripObserver(logger, meter)
	if err != nil {
		return nil, err
	}
	if err := app.activeTrips(meter, repo); err != nil {
		return nil, err
	}
	createTrip := create.New(repo, history, tx, keys, runtime.Clock{}, runtime.IDs{}, observer)
	getTrip := get.New(repo)
	app.broker, err = kafka.New(kafka.Config{DialAddress: cfg.BrokerDialAddress, Brokers: cfg.BrokerBrokers, Topic: cfg.TripCommandsTopic, Group: cfg.ConsumerGroup, Timeout: cfg.BrokerTimeout, BatchSize: cfg.ConsumerBatchSize}, meter)
	if err != nil {
		return nil, err
	}
	retryCounter, err := meter.Int64Counter("tripgo.retry.attempts")
	if err != nil {
		return nil, err
	}
	limiterCounter, err := meter.Int64Counter("tripgo.ratelimit.decisions")
	if err != nil {
		return nil, err
	}
	retry := resilience.Retry{Backoff: resilience.Backoff{Initial: cfg.PushBackoffInitial, Max: cfg.PushBackoffMax, Multiplier: cfg.PushBackoffMultiplier, Jitter: cfg.PushBackoffJitter}, Attempts: cfg.PushRetryMaxAttempts, Counter: retryCounter, Logger: logger}
	app.broker.SetRetry(retry)
	outbox := outboxrepo.New(app.pool, cfg.DatabaseQueryTimeout)
	finishTrip := finish.New(repo, history, tx, runtime.Clock{}, observer).WithOutbox(outbox)
	outboxTx := transaction.NewTransactionManager(app.pool, cfg.BrokerTimeout*time.Duration(cfg.OutboxBatchSize+1)+cfg.DatabaseQueryTimeout)
	app.outbox, err = outboxworker.New(outbox, outboxTx, app.broker, cfg.TripEventsTopic, cfg.OutboxPollInterval, cfg.BrokerTimeout, cfg.OutboxBatchSize, retry, logger, meter)
	if err != nil {
		return nil, err
	}
	commands := create.NewCommand(createTrip, commandrepo.New(cfg.DatabaseQueryTimeout))
	app.consumer, err = tripcommands.New(tripcommands.Config{DLQTopic: cfg.TripCommandsDLQTopic, Workers: cfg.ConsumerWorkers, Timeout: cfg.CommandTimeout}, app.broker, commands, logger, meter)
	if err != nil {
		return nil, err
	}
	positionObserver, err := telemetry.NewPositionObserver(meter)
	if err != nil {
		return nil, err
	}
	if cfg.PushTransport == "http" {
		app.push, err = push.New(cfg.PushHTTPURL, cfg.PushRequestTimeout, providers.Traces)
	} else {
		app.push, err = push.NewGRPC(cfg.PushGRPCAddr, cfg.PushRequestTimeout, providers.Traces, meter)
	}
	if err != nil {
		return nil, err
	}
	app.push = push.WithResilience(app.push, retry, resilience.NewLimiter(cfg.PushRateLimitRPS, cfg.PushRateLimitBurst, limiterCounter, logger))
	app.positions = positions.New(positions.Config{
		Workers: cfg.PositionWorkers, QueueSize: cfg.PositionQueueSize,
		StaleAfter: cfg.PositionStaleAfter, RequestTimeout: cfg.PushRequestTimeout,
	}, repo, app.push, runtime.NewTicker(cfg.PositionCheckInterval), positionObserver, logger, providers.Traces.Tracer("trip-service/positions"))
	positionRepo := positionrepo.New(app.pool, cfg.DatabaseQueryTimeout)
	savePosition := saveposition.New(repo, positionRepo, tx, runtime.Clock{}, positionObserver)
	listPositions := listpositions.New(repo, positionRepo)
	writer := response.New(logger)
	handler := httptransport.NewHandler(createhandler.New(createTrip, writer), gethandler.New(getTrip, writer), finishhandler.New(finishTrip, writer), app.pool, cfg.DatabaseQueryTimeout, writer, logger).WithPositions(positionsave.New(savePosition, app.positions, writer), positionlist.New(listPositions, writer))
	router, err := httptransport.NewRouter(logger, handler, writer)
	if err != nil {
		return nil, err
	}
	wrappers, err := middleware.New(logger, writer, providers.Traces, meter)
	if err != nil {
		return nil, err
	}
	app.Server = &http.Server{
		Addr: cfg.HTTPAddr, Handler: wrappers.Wrap(router),
		ReadTimeout: cfg.HTTPReadTimeout, ReadHeaderTimeout: cfg.HTTPReadHeaderTimeout,
		WriteTimeout: cfg.HTTPWriteTimeout, IdleTimeout: cfg.HTTPIdleTimeout,
	}
	options, err := grpcmiddleware.Options(logger, providers.Traces, meter)
	if err != nil {
		return nil, err
	}
	app.GRPC = grpc.NewServer(options...)
	tripv1.RegisterTripServiceServer(app.GRPC, grpctransport.New(grpccreate.New(createTrip), grpcget.New(getTrip), grpcfinish.New(finishTrip), grpcadd.New(savePosition, app.positions), grpclist.New(listPositions)))
	app.health = health.NewServer()
	app.health.SetServingStatus("", healthv1.HealthCheckResponse_SERVING)
	app.health.SetServingStatus(tripv1.TripService_ServiceDesc.ServiceName, healthv1.HealthCheckResponse_SERVING)
	healthv1.RegisterHealthServer(app.GRPC, app.health)
	reflection.Register(app.GRPC)
	return app, nil
}

func (a *App) activeTrips(meter metric.Meter, repo *trip.Repository) error {
	gauge, err := meter.Int64ObservableGauge("tripgo.trips.active", metric.WithUnit("{trip}"))
	if err != nil {
		return fmt.Errorf("active trips gauge: %w", err)
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, observer metric.Observer) error {
		count, err := repo.CountActive(ctx)
		if err != nil {
			return fmt.Errorf("observe active trips: %w", err)
		}
		observer.ObserveInt64(gauge, count)
		return nil
	}, gauge)
	if err != nil {
		return fmt.Errorf("active trips callback: %w", err)
	}
	return nil
}
