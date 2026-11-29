package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"

	"github.com/pwa-kit/notifications/internal/application"
	"github.com/pwa-kit/notifications/internal/config"
	"github.com/pwa-kit/notifications/internal/observability"
	"github.com/pwa-kit/notifications/internal/repository/sqlite"
	"github.com/pwa-kit/notifications/internal/transport/grpcapi"
	"github.com/pwa-kit/notifications/internal/transport/httpapi"
	pushsender "github.com/pwa-kit/notifications/internal/webpush"
	notificationsv1 "github.com/pwa-kit/notifications/pkg/grpc-api"
)

func main() {
	configPath := flag.String("config", "config.yaml", "path to YAML configuration")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(context.Background(), *configPath, logger); err != nil {
		logger.Error("service stopped", "error", err)
		os.Exit(1)
	}
}

func run(parent context.Context, configPath string, logger *slog.Logger) error {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(cfg.Database.Path); dir != "." {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return fmt.Errorf("create database directory: %w", err)
		}
	}
	ctx, cancelSignals := signal.NotifyContext(parent, syscall.SIGINT, syscall.SIGTERM)
	defer cancelSignals()
	shutdownOTEL, err := observability.Setup(ctx)
	if err != nil {
		return fmt.Errorf("configure OpenTelemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownOTEL(shutdownCtx)
	}()
	store, err := sqlite.Open(ctx, cfg.Database.Path)
	if err != nil {
		return err
	}
	defer store.Close()
	sender := pushsender.New(cfg.VAPID.Subject, cfg.Delivery.RequestTimeout, cfg.Delivery.MaxRetries, logger)
	service := application.New(store, sqlite.SubscriptionStore{Store: store}, sender, cfg.Delivery.Concurrency, cfg.Delivery.MaxPayloadBytes, logger)
	if err := service.SyncApplications(ctx, cfg.Applications); err != nil {
		return fmt.Errorf("sync applications: %w", err)
	}

	httpListener, err := net.Listen("tcp", cfg.HTTP.Address)
	if err != nil {
		return fmt.Errorf("listen HTTP: %w", err)
	}
	grpcListener, err := net.Listen("tcp", cfg.GRPC.Address)
	if err != nil {
		httpListener.Close()
		return fmt.Errorf("listen gRPC: %w", err)
	}
	httpHandler, err := httpapi.New(service, cfg.HTTP.MaxBodyBytes, logger, store.Ping)
	if err != nil {
		httpListener.Close()
		grpcListener.Close()
		return err
	}
	httpServer := &http.Server{Handler: httpHandler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	grpcServer := grpc.NewServer(grpc.StatsHandler(otelgrpc.NewServerHandler()), grpc.UnaryInterceptor(observability.UnaryServerInterceptor()))
	notificationsv1.RegisterNotificationsServer(grpcServer, grpcapi.New(service))
	errCh := make(chan error, 2)
	go func() {
		logger.Info("HTTP listener started", "address", cfg.HTTP.Address)
		if err := httpServer.Serve(httpListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		logger.Info("gRPC listener started", "address", cfg.GRPC.Address)
		if err := grpcServer.Serve(grpcListener); err != nil {
			errCh <- err
		}
	}()
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errCh:
		cancelSignals()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("HTTP shutdown timed out")
	}
	grpcDone := make(chan struct{})
	go func() { grpcServer.GracefulStop(); close(grpcDone) }()
	select {
	case <-grpcDone:
	case <-shutdownCtx.Done():
		grpcServer.Stop()
	}
	if err := service.Wait(shutdownCtx); err != nil {
		logger.Warn("active deliveries did not finish before shutdown timeout")
	}
	return serveErr
}
