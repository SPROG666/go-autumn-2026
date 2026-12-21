package container

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"google.golang.org/grpc"
)

func (a *App) Run(ctx context.Context) error {
	var listen net.ListenConfig
	listener, err := listen.Listen(ctx, "tcp", a.Server.Addr)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.ShutdownTimeout)
		defer cancel()
		return errors.Join(fmt.Errorf("listen HTTP: %w", err), a.Close(cleanup))
	}
	grpcListener, err := listen.Listen(ctx, "tcp", a.cfg.GRPCAddr)
	if err != nil {
		_ = listener.Close()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.ShutdownTimeout)
		defer cancel()
		return errors.Join(fmt.Errorf("listen gRPC: %w", err), a.Close(cleanup))
	}
	a.consumer.Start(context.WithoutCancel(ctx))
	a.outbox.Start(context.WithoutCancel(ctx))
	a.positions.Start(context.WithoutCancel(ctx))
	serveErrors := make(chan error, 2)
	go func() { serveErrors <- a.Server.Serve(listener) }()
	go func() { serveErrors <- a.GRPC.Serve(grpcListener) }()
	a.Logger.InfoContext(ctx, "service started", "addr", listener.Addr().String())
	var runErr error
	select {
	case err := <-serveErrors:
		if !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, grpc.ErrServerStopped) {
			runErr = fmt.Errorf("serve transport: %w", err)
		}
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.ShutdownTimeout)
	defer cancel()
	a.Logger.InfoContext(shutdown, "service stopping")
	a.health.Shutdown()
	grpcStopped := make(chan struct{})
	go func() { a.GRPC.GracefulStop(); close(grpcStopped) }()
	if err := a.Server.Shutdown(shutdown); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("graceful shutdown: %w", err), a.Server.Close())
	}
	select {
	case <-grpcStopped:
	case <-shutdown.Done():
		a.GRPC.Stop()
		<-grpcStopped
	}
	runErr = errors.Join(runErr, a.Close(shutdown))
	if shutdown.Err() != nil {
		a.Logger.ErrorContext(shutdown, "shutdown budget exhausted", "error", shutdown.Err())
	} else {
		a.Logger.InfoContext(shutdown, "service stopped")
	}
	return runErr
}

func (a *App) Close(ctx context.Context) error {
	var closeErr error
	if a.outbox != nil {
		closeErr = a.outbox.Stop(ctx)
		a.outbox = nil
	}
	if a.consumer != nil {
		closeErr = errors.Join(closeErr, a.consumer.Stop(ctx))
		a.consumer = nil
	}
	if a.positions != nil {
		closeErr = errors.Join(closeErr, a.positions.Stop(ctx))
		a.positions = nil
	}
	if a.push != nil {
		a.push.Close()
		a.push = nil
	}
	if a.broker != nil {
		closeErr = errors.Join(closeErr, a.broker.Close(ctx))
		a.broker = nil
	}
	if a.telemetry != nil {
		if err := a.telemetry.Shutdown(ctx); err != nil {
			a.Logger.WarnContext(ctx, "telemetry shutdown incomplete", "error", err)
		}
		a.telemetry = nil
	}
	if a.pool != nil {
		closed := make(chan struct{})
		pool := a.pool
		a.pool = nil
		go func() { pool.Close(); close(closed) }()
		select {
		case <-closed:
		case <-ctx.Done():
			closeErr = errors.Join(closeErr, fmt.Errorf("shutdown budget exhausted closing PostgreSQL: %w", ctx.Err()))
		}
	}
	return closeErr
}
