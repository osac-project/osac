// Command ai-grid-relay authenticates OSAC sessions and relays permitted AI Grid API calls.
// Adapted from the Apache-2.0 AI Grid provider console relay at revision 840bd4d.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/osac/proxy/internal/aigrid/api"
	"github.com/osac/proxy/internal/aigrid/backend"
	"github.com/osac/proxy/internal/aigrid/config"
	"github.com/osac/proxy/internal/aigrid/perses"
	"github.com/osac/proxy/internal/aigrid/relay"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Parse(os.Args[1:], config.OSLookupEnv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	backendCfg := backend.Config{
		Address:      cfg.BackendAddress,
		CAFile:       cfg.BackendCAFile,
		ServerName:   cfg.BackendServerName,
		Timeout:      cfg.BackendTimeout,
		WriteTimeout: cfg.BackendWriteTimeout,
	}
	client, err := backend.Dial(backendCfg)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	// The browser's Connect calls to the backend's own RPCs, on the same address as the gRPC client.
	connectRelay, err := relay.New(relay.Config{
		Backend: backendCfg,
		Logger:  logger,
	})
	if err != nil {
		return err
	}

	var persesRelay *perses.Relay
	if cfg.PersesURL != "" {
		persesRelay, err = perses.New(perses.Config{
			URL:        cfg.PersesURL,
			Project:    cfg.PersesProject,
			CAFile:     cfg.PersesCAFile,
			ServerName: cfg.PersesServerName,
			Insecure:   cfg.PersesInsecure,
			Timeout:    cfg.PersesTimeout,
			Logger:     logger,
		})
		if err != nil {
			return err
		}
	}
	app, err := api.NewApp(cfg, logger, client, connectRelay, persesRelay)
	if err != nil {
		return err
	}
	getCertificate, err := loadServingCertificate(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              cfg.ListenAddr(),
		Handler:           app.Handler(),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: getCertificate},
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      config.WriteTimeout,
		IdleTimeout:       time.Minute,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("starting AI Grid relay", "addr", srv.Addr, "backend", cfg.BackendAddress)
		serveErr := srv.ListenAndServeTLS("", "")
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-errCh:
		return err
	case sig := <-stop:
		logger.Info("shutting down", "signal", sig.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	logger.Info("server stopped")
	return nil
}
