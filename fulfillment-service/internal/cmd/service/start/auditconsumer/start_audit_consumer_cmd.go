/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package auditconsumer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/shutdown"
	"github.com/osac-project/osac/fulfillment-service/internal/trust"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

const (
	auditTopicPrefix      = "osac.audit."
	auditGroupID          = "osac.audit.fulfillment"
	topicDiscoveryBackoff = 5 * time.Second
	consumerSessionLimit  = time.Minute
)

type runnerContext struct {
	logger     *slog.Logger
	flags      *pflag.FlagSet
	healthAddr string
	args       struct {
		caFiles []string
	}
}

// Cmd creates the `start audit-consumer` command.
func Cmd() *cobra.Command {
	runner := &runnerContext{}
	command := &cobra.Command{
		Use:                   "audit-consumer [FLAG...]",
		Short:                 "Consume and persist audit records",
		DisableFlagsInUseLine: true,
		Args:                  cobra.NoArgs,
		RunE:                  runner.run,
	}
	database.AddFlags(command.Flags())
	kafka.AddFlags(command.Flags())
	command.Flags().StringSliceVar(&runner.args.caFiles, "ca-file", nil, "Trusted CA certificate files.")
	command.Flags().StringVar(&runner.healthAddr, "health-listener-address", ":8003", "Address for the health listener.")
	return command
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
	ctx, cancel := context.WithCancel(cmd.Context())
	c.logger = logging.LoggerFromContext(ctx)
	c.flags = cmd.Flags()

	sequence, err := shutdown.NewSequence().
		SetLogger(c.logger).
		AddSignals(syscall.SIGTERM, syscall.SIGINT).
		AddContext("context", shutdown.LowPriority, cancel).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create shutdown sequence: %w", err)
	}
	healthListener, err := net.Listen("tcp", c.healthAddr)
	if err != nil {
		return fmt.Errorf("failed to create health listener: %w", err)
	}
	health := &consumerHealth{}
	healthServer := &http.Server{
		Handler:           health.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() {
		if serveErr := healthServer.Serve(healthListener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			c.logger.ErrorContext(ctx, "Audit consumer health server failed", slog.Any("error", serveErr))
			if ctx.Err() == nil {
				sequence.Start(1)
			}
		}
	}()
	sequence.AddHttpServer("health", shutdown.HighPriority, healthServer)
	caPool, err := trust.NewCertPool().
		SetLogger(c.logger).
		AddSystemFiles(true).
		AddKubernetesFiles(true).
		AddFiles(c.args.caFiles...).
		Build()
	if err != nil {
		return fmt.Errorf("failed to load trusted CA certificates: %w", err)
	}
	kafkaTool, err := kafka.NewTool().
		SetLogger(c.logger).
		SetFlags(c.flags).
		SetCAPool(caPool).
		Build()
	if err != nil {
		return err
	}

	dbTool, err := database.NewTool().SetLogger(c.logger).SetFlags(c.flags).Build()
	if err != nil {
		return err
	}
	if err = dbTool.Wait(ctx); err != nil {
		return err
	}
	pool, err := dbTool.Pool(ctx)
	if err != nil {
		return err
	}
	sequence.AddDatabasePool("database", shutdown.LowPriority, pool)

	txManager, err := database.NewTxManager().
		SetLogger(c.logger).
		SetPool(pool).
		Build()
	if err != nil {
		return fmt.Errorf("failed to create audit record transaction manager: %w", err)
	}

	consumer, err := servers.NewAuditConsumer().
		SetLogger(c.logger).
		SetTxManager(txManager).
		SetBrokers(kafkaTool.Brokers()).
		SetConfig(kafkaTool.Config()).
		SetTopicPrefix(auditTopicPrefix).
		SetGroupID(auditGroupID).
		SetTopicDiscoveryBackoff(topicDiscoveryBackoff).
		SetSessionLimit(consumerSessionLimit).
		Build()
	if err != nil {
		return fmt.Errorf("failed to configure audit consumer: %w", err)
	}
	done := make(chan struct{})
	sequence.AddFunction("audit consumer", shutdown.HighPriority, func(shutdownCtx context.Context) error {
		cancel()
		health.ready.Store(false)
		select {
		case <-done:
			return nil
		case <-shutdownCtx.Done():
			return shutdownCtx.Err()
		}
	})
	health.ready.Store(true)
	go func() {
		err := consumer.Run(ctx)
		health.ready.Store(false)
		close(done)
		if err != nil && !errors.Is(err, context.Canceled) {
			c.logger.ErrorContext(ctx, "Audit consumer stopped with error", slog.Any("error", err))
			sequence.Start(1)
		}
	}()
	return sequence.Wait()
}

type consumerHealth struct {
	ready atomic.Bool
}

func (h *consumerHealth) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !h.ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintln(w, "ok")
	})
	return mux
}
