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

type runnerContext struct {
	logger *slog.Logger
	flags  *pflag.FlagSet
	args   struct {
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
	return command
}

func (c *runnerContext) run(cmd *cobra.Command, _ []string) error {
	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()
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

	topicPrefix := "osac.audit."
	groupID := "osac.audit.fulfillment"
	consumer, err := servers.NewAuditConsumer(
		c.logger,
		pool,
		kafkaTool.Brokers(),
		kafkaTool.Config(),
		topicPrefix,
		groupID,
		5*time.Second,
		time.Minute,
	)
	if err != nil {
		return fmt.Errorf("failed to configure audit consumer: %w", err)
	}
	done := make(chan struct{})
	sequence.AddFunction("audit consumer", shutdown.HighPriority, func(shutdownCtx context.Context) error {
		cancel()
		select {
		case <-done:
			return nil
		case <-shutdownCtx.Done():
			return shutdownCtx.Err()
		}
	})
	go func() {
		defer close(done)
		if err := consumer.Run(ctx); err != nil {
			if !errors.Is(err, context.Canceled) {
				c.logger.ErrorContext(ctx, "Audit consumer stopped with error", slog.Any("error", err))
				sequence.Start(1)
			}
		}
	}()
	return sequence.Wait()
}
