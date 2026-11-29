package positions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/SPROG666/go-autumn-2026/internal/domain/position"
)

type Config struct {
	Workers        int
	QueueSize      int
	StaleAfter     time.Duration
	RequestTimeout time.Duration
}

type task struct {
	trip   position.StaleTrip
	source trace.SpanContext
	cancel context.CancelCauseFunc
}

var errPositionReceived = errors.New("position received")

type scanCursor struct {
	at time.Time
	id uuid.UUID
}

type Pool struct {
	cfg       Config
	trips     tripRepository
	push      gateway
	ticker    Ticker
	observer  observer
	logger    *slog.Logger
	tracer    trace.Tracer
	queue     chan *task
	mu        sync.Mutex
	pending   map[uuid.UUID]*task
	active    int64
	stopScan  context.CancelFunc
	abortJobs context.CancelFunc
	done      chan struct{}

	cancelledDuringScan map[uuid.UUID]struct{} // Non-nil only while a scan is in progress; protected by mu.
}

func New(cfg Config, trips tripRepository, push gateway, ticker Ticker, observer observer, logger *slog.Logger, tracer trace.Tracer) *Pool {
	return &Pool{
		cfg: cfg, trips: trips, push: push, ticker: ticker, observer: observer,
		logger: logger, tracer: tracer, queue: make(chan *task, cfg.QueueSize),
		pending: make(map[uuid.UUID]*task), done: make(chan struct{}),
	}
}

func (p *Pool) Start(ctx context.Context) {
	scanCtx, stop := context.WithCancel(ctx)
	jobCtx, abort := context.WithCancel(context.WithoutCancel(ctx))
	p.stopScan, p.abortJobs = stop, abort
	go p.run(scanCtx, jobCtx)
}

func (p *Pool) run(scanCtx, jobCtx context.Context) {
	defer close(p.done)
	defer p.abortJobs()
	var workers sync.WaitGroup
	for range p.cfg.Workers {
		workers.Go(func() {
			for item := range p.queue {
				p.process(jobCtx, item)
			}
		})
	}
	p.observer.Queue(jobCtx, 0)
	p.observer.Active(jobCtx, 0)
	p.scan(scanCtx)
	p.ticker.Stop()
	close(p.queue)
	workers.Wait()
}

func (p *Pool) Stop(ctx context.Context) error {
	if p.stopScan == nil {
		p.ticker.Stop()
		return nil
	}
	p.stopScan()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		p.abortJobs()
		<-p.done
		return fmt.Errorf("position workers shutdown: %w", ctx.Err())
	}
}

func (p *Pool) scan(ctx context.Context) {
	var cursor *scanCursor
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.ticker.C():
			if ctx.Err() != nil {
				return
			}
			cursor = p.check(ctx, cursor)
		}
	}
}

func (p *Pool) check(ctx context.Context, cursor *scanCursor) *scanCursor {
	ctx, span := p.tracer.Start(ctx, "positions.scan")
	defer span.End()
	p.mu.Lock()
	p.cancelledDuringScan = make(map[uuid.UUID]struct{})
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.cancelledDuringScan = nil
		p.mu.Unlock()
	}()
	trips, err := p.trips.Stale(ctx, p.cfg.StaleAfter)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "stale_query")
		p.logger.WarnContext(ctx, "stale trips scan failed", "error", err)
		return cursor
	}
	start := 0
	if cursor != nil {
		start = sort.Search(len(trips), func(i int) bool {
			order := trips[i].LastActivityAt.Compare(cursor.at)
			return order > 0 || order == 0 && bytes.Compare(trips[i].ID[:], cursor.id[:]) > 0
		})
		if start == len(trips) {
			start = 0
			cursor = nil
		}
	}
	for offset := range trips {
		value := trips[(start+offset)%len(trips)]
		if ctx.Err() != nil {
			return cursor
		}
		if !p.enqueue(ctx, value) {
			return cursor
		}
		if cursor == nil {
			cursor = &scanCursor{}
		}
		cursor.at, cursor.id = value.LastActivityAt, value.ID
	}
	return nil
}

func (p *Pool) enqueue(ctx context.Context, value position.StaleTrip) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, cancelled := p.cancelledDuringScan[value.ID]; cancelled {
		return true
	}
	if _, exists := p.pending[value.ID]; exists {
		p.observer.Check(ctx, "duplicate")
		return true
	}
	item := &task{trip: value, source: trace.SpanContextFromContext(ctx)}
	// Publish the token and channel item under the same lock as cancellation.
	p.pending[value.ID] = item
	select {
	case p.queue <- item:
		p.observer.Check(ctx, "queued")
		p.observer.Queue(ctx, int64(len(p.queue)))
		return true
	default:
		delete(p.pending, value.ID)
		p.observer.Check(ctx, "dropped")
		p.logger.WarnContext(ctx, "position request queue full", "trip_id", value.ID)
		return false
	}
}

func (p *Pool) Cancel(id uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cancelledDuringScan != nil {
		p.cancelledDuringScan[id] = struct{}{}
	}
	if item, exists := p.pending[id]; exists {
		if item.cancel != nil {
			item.cancel(errPositionReceived)
		} else {
			delete(p.pending, id)
		}
	}
}

func (p *Pool) process(ctx context.Context, item *task) {
	p.mu.Lock()
	p.observer.Queue(ctx, int64(len(p.queue)))
	if p.pending[item.trip.ID] != item {
		p.observer.Cancelled(ctx)
		p.mu.Unlock()
		return
	}
	requestCtx, cancelTimeout := context.WithTimeout(ctx, p.cfg.RequestTimeout)
	requestCtx, cancelRequest := context.WithCancelCause(requestCtx)
	item.cancel = cancelRequest
	p.active++
	p.observer.Active(ctx, p.active)
	p.mu.Unlock()
	defer cancelTimeout()
	defer cancelRequest(nil)
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.pending[item.trip.ID] == item {
			delete(p.pending, item.trip.ID)
		}
		p.active--
		p.observer.Active(ctx, p.active)
	}()
	if requestCtx.Err() != nil {
		if errors.Is(context.Cause(requestCtx), errPositionReceived) {
			p.observer.Cancelled(ctx)
		}
		return
	}
	options := []trace.SpanStartOption{trace.WithNewRoot()}
	if item.source.IsValid() {
		options = append(options, trace.WithLinks(trace.Link{SpanContext: item.source}))
	}
	requestCtx, span := p.tracer.Start(requestCtx, "positions.request", options...)
	defer span.End()
	started := time.Now()
	result := "success"
	if err := p.push.RequestPosition(requestCtx, item.trip); err != nil {
		if errors.Is(context.Cause(requestCtx), errPositionReceived) &&
			(errors.Is(err, context.Canceled) || errors.Is(err, errPositionReceived)) {
			result = "cancelled_in_flight"
			p.logger.InfoContext(requestCtx, "position request cancelled after position received", "trip_id", item.trip.ID)
		} else {
			result = "error"
			span.RecordError(err)
			span.SetStatus(codes.Error, "push_error")
			p.logger.WarnContext(requestCtx, "position request failed", "trip_id", item.trip.ID, "error", err)
		}
	}
	p.observer.Requested(requestCtx, result, time.Since(started))
}
