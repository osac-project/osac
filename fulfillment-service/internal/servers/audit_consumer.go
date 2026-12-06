/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// AuditConsumer consumes audit records from Kafka.
type AuditConsumer interface {
	Run(context.Context) error
}

type auditConsumer struct {
	logger                *slog.Logger
	recordDAO             *dao.GenericDAO[*privatev1.AuditRecord]
	txManager             database.TxManager
	kafkaBrokers          []string
	kafkaConfig           *sarama.Config
	topicPrefix           string
	groupID               string
	topicDiscoveryBackoff time.Duration
	sessionLimit          time.Duration
}

// auditTenancyLogic allows trusted internal audit writes for any explicitly
// attributed tenant. The consumer only creates records; it does not use DAO reads.
type auditTenancyLogic struct{}

func (auditTenancyLogic) DetermineAssignableTenants(context.Context) (collections.Set[string], error) {
	return auth.AllTenants, nil
}

// Audit records must carry their owner in metadata; they are never defaulted.
func (auditTenancyLogic) DetermineDefaultTenant(context.Context) (string, error) {
	return "", errors.New("audit records require an explicit owning tenant")
}

// Audit consumer only creates records. No DAO reads are visible under this policy.
func (auditTenancyLogic) DetermineVisibility(context.Context) (*auth.Visibility, error) {
	return auth.ZeroVisibility(), nil
}

// NewAuditConsumer creates a consumer that persists audit records using its database pool.
func NewAuditConsumer(
	logger *slog.Logger,
	pool *pgxpool.Pool,
	brokers []string,
	config *sarama.Config,
	topicPrefix, groupID string,
	topicDiscoveryBackoff, sessionLimit time.Duration,
) (AuditConsumer, error) {
	switch {
	case logger == nil:
		return nil, errors.New("logger is mandatory")
	case pool == nil:
		return nil, errors.New("database connection pool is mandatory")
	case config == nil:
		return nil, errors.New("kafka configuration is mandatory")
	case len(brokers) == 0:
		return nil, errors.New("kafka brokers are mandatory")
	case topicPrefix == "":
		return nil, errors.New("audit topic prefix is mandatory")
	case groupID == "":
		return nil, errors.New("kafka consumer group ID is mandatory")
	case topicDiscoveryBackoff <= 0:
		return nil, errors.New("topic discovery backoff must be positive")
	case sessionLimit <= 0:
		return nil, errors.New("consumer session limit must be positive")
	}
	txManager, err := database.NewTxManager().
		SetLogger(logger).
		SetPool(pool).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create audit record transaction manager: %w", err)
	}
	tenancy := auditTenancyLogic{}
	recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
		SetLogger(logger).
		SetTableName("audit_records").
		SetTenancyLogic(tenancy).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create audit record DAO: %w", err)
	}
	return &auditConsumer{
		logger:                logger,
		recordDAO:             recordDAO,
		txManager:             txManager,
		kafkaBrokers:          append([]string(nil), brokers...),
		kafkaConfig:           config,
		topicPrefix:           topicPrefix,
		groupID:               groupID,
		topicDiscoveryBackoff: topicDiscoveryBackoff,
		sessionLimit:          sessionLimit,
	}, nil
}

// Run consumes audit records from Kafka until ctx is canceled.
func (c *auditConsumer) Run(ctx context.Context) error {
	discoveryClient, err := sarama.NewClient(c.kafkaBrokers, c.kafkaConfig)
	if err != nil {
		return fmt.Errorf("failed to create Kafka topic discovery client: %w", err)
	}
	defer func() {
		if closeErr := discoveryClient.Close(); closeErr != nil {
			c.logger.ErrorContext(ctx, "Failed to close Kafka topic discovery client", slog.Any("error", closeErr))
		}
	}()
	group, err := newAuditConsumerGroup(c.kafkaBrokers, c.kafkaConfig, c.groupID)
	if err != nil {
		return fmt.Errorf("failed to create Kafka consumer group: %w", err)
	}

	handler := &auditConsumerGroupHandler{
		processor: &auditPartitionProcessor{
			logger: c.logger, recordDAO: c.recordDAO, txManager: c.txManager, topicPrefix: c.topicPrefix,
		},
	}
	errorsDone := make(chan struct{})
	go func() {
		defer close(errorsDone)
		for err := range group.Errors() {
			if err != nil {
				c.logger.ErrorContext(ctx, "Audit consumer group reported an error",
					slog.String("error_type", auditConsumerErrorType(err)))
			}
		}
	}()
	defer func() {
		if closeErr := group.Close(); closeErr != nil {
			c.logger.ErrorContext(ctx, "Failed to close audit consumer group", slog.Any("error", closeErr))
		}
		<-errorsDone
	}()

	for ctx.Err() == nil {
		topics, err := auditTopics(discoveryClient, c.topicPrefix)
		if err != nil {
			c.logger.ErrorContext(ctx, "Failed to discover audit topics; retrying",
				slog.Any("error", err))
			if err := waitForAuditTopicRefresh(ctx, c.topicDiscoveryBackoff); err != nil {
				return nil
			}
			continue
		}
		if len(topics) == 0 {
			if err := waitForAuditTopicRefresh(ctx, c.topicDiscoveryBackoff); err != nil {
				return nil
			}
			continue
		}

		sessionCtx, cancelSession := context.WithTimeout(ctx, c.sessionLimit)
		err = group.Consume(sessionCtx, topics, handler)
		cancelSession()
		if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			c.logger.ErrorContext(ctx, "Audit consumer group failed; retrying",
				slog.Any("error", err))
			if err := waitForAuditTopicRefresh(ctx, c.topicDiscoveryBackoff); err != nil {
				return nil
			}
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	return nil
}

func auditConsumerErrorType(err error) string {
	if err == nil {
		return "unknown"
	}
	var consumerErr sarama.ConsumerError
	if errors.As(err, &consumerErr) {
		return "consumer"
	}
	return "other"
}

func waitForAuditTopicRefresh(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func auditTopics(client sarama.Client, prefix string) ([]string, error) {
	if err := client.RefreshMetadata(); err != nil {
		return nil, fmt.Errorf("failed to refresh Kafka metadata: %w", err)
	}
	allTopics, err := client.Topics()
	if err != nil {
		return nil, fmt.Errorf("failed to list Kafka topics: %w", err)
	}
	topics := make([]string, 0, len(allTopics))
	for _, topic := range allTopics {
		if strings.HasPrefix(topic, prefix) && len(topic) > len(prefix) {
			topics = append(topics, topic)
		}
	}
	slices.Sort(topics)
	return slices.Compact(topics), nil
}

type auditPartitionProcessor struct {
	logger      *slog.Logger
	recordDAO   *dao.GenericDAO[*privatev1.AuditRecord]
	txManager   database.TxManager
	topicPrefix string
}

func (p *auditPartitionProcessor) process(ctx context.Context, message *sarama.ConsumerMessage) error {
	record := &privatev1.AuditRecord{}
	if err := proto.Unmarshal(message.Value, record); err != nil {
		p.logger.WarnContext(ctx, "Dropping invalid audit record",
			slog.String("reason", "Could not decode Kafka message as an audit record"))
		return nil
	}
	metadata := record.GetMetadata()
	if metadata == nil || record.GetId() == "" || metadata.GetTenant() == "" {
		p.logger.WarnContext(ctx, "Dropping invalid audit record",
			slog.String("reason", "Audit record is missing its ID or owning tenant"))
		return nil
	}
	owner := metadata.GetTenant()
	topicOwner := strings.TrimPrefix(message.Topic, p.topicPrefix)
	if !strings.HasPrefix(message.Topic, p.topicPrefix) ||
		topicOwner != owner {
		p.logger.WarnContext(ctx, "Dropping invalid audit record",
			slog.String("reason", "Kafka topic owner does not match audit record tenant"))
		return nil
	}
	err := p.txManager.Run(ctx, func(txCtx context.Context) error {
		_, err := p.recordDAO.Create().SetObject(record).Do(txCtx)
		return err
	})
	if err == nil || isAuditRecordAlreadyExists(err) {
		return nil
	}
	return fmt.Errorf("failed to persist audit record: %w", err)
}

func isAuditRecordAlreadyExists(err error) bool {
	var alreadyExists *dao.ErrAlreadyExists
	return errors.As(err, &alreadyExists) && alreadyExists.ConstraintName == "audit_records_pkey"
}

func newAuditConsumerGroup(brokers []string, config *sarama.Config, groupID string) (sarama.ConsumerGroup, error) {
	groupConfig := *config
	groupConfig.Consumer.Group.Rebalance.GroupStrategies = []sarama.BalanceStrategy{sarama.NewBalanceStrategyRoundRobin()}
	groupConfig.Consumer.Offsets.Initial = sarama.OffsetOldest
	groupConfig.Consumer.Return.Errors = true
	return sarama.NewConsumerGroup(brokers, groupID, &groupConfig)
}

type auditConsumerGroupHandler struct {
	processor *auditPartitionProcessor
}

func (h *auditConsumerGroupHandler) Setup(sarama.ConsumerGroupSession) error   { return nil }
func (h *auditConsumerGroupHandler) Cleanup(sarama.ConsumerGroupSession) error { return nil }

func (h *auditConsumerGroupHandler) ConsumeClaim(
	session sarama.ConsumerGroupSession,
	claim sarama.ConsumerGroupClaim,
) error {
	for {
		select {
		case <-session.Context().Done():
			return nil
		case message, ok := <-claim.Messages():
			if !ok {
				return nil
			}
			if err := h.processor.process(session.Context(), message); err != nil {
				return err
			}
			session.MarkMessage(message, "")
		}
	}
}
