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

// AuditConsumerBuilder configures an audit consumer.
type AuditConsumerBuilder struct {
	logger                *slog.Logger
	pool                  *pgxpool.Pool
	brokers               []string
	config                *sarama.Config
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

// NewAuditConsumer creates an audit consumer builder.
func NewAuditConsumer() *AuditConsumerBuilder {
	return &AuditConsumerBuilder{}
}

// SetLogger sets the logger used by the audit consumer. This is mandatory.
func (b *AuditConsumerBuilder) SetLogger(value *slog.Logger) *AuditConsumerBuilder {
	b.logger = value
	return b
}

// SetPool sets the database connection pool used to create transactions for persisting audit records. This is mandatory.
func (b *AuditConsumerBuilder) SetPool(value *pgxpool.Pool) *AuditConsumerBuilder {
	b.pool = value
	return b
}

// SetBrokers sets the Kafka broker addresses used for topic discovery and consumption. This is mandatory and must
// contain at least one address.
func (b *AuditConsumerBuilder) SetBrokers(value []string) *AuditConsumerBuilder {
	b.brokers = value
	return b
}

// SetConfig sets the Sarama configuration used for topic discovery and consumption. This is mandatory.
func (b *AuditConsumerBuilder) SetConfig(value *sarama.Config) *AuditConsumerBuilder {
	b.config = value
	return b
}

// SetTopicPrefix sets the prefix used to discover audit topics. The suffix must match the record's owning tenant.
// This is mandatory and must not be empty.
func (b *AuditConsumerBuilder) SetTopicPrefix(value string) *AuditConsumerBuilder {
	b.topicPrefix = value
	return b
}

// SetGroupID sets the Kafka consumer group ID used to coordinate consumption and track offsets. This is mandatory
// and must not be empty.
func (b *AuditConsumerBuilder) SetGroupID(value string) *AuditConsumerBuilder {
	b.groupID = value
	return b
}

// SetTopicDiscoveryBackoff sets the delay before rediscovering topics when discovery fails, no audit topics exist,
// or a consumption session returns a retryable error. This is mandatory and must be positive.
func (b *AuditConsumerBuilder) SetTopicDiscoveryBackoff(value time.Duration) *AuditConsumerBuilder {
	b.topicDiscoveryBackoff = value
	return b
}

// SetSessionLimit sets the timeout for each consumption session, after which audit topics are rediscovered.
// This is mandatory and must be positive.
func (b *AuditConsumerBuilder) SetSessionLimit(value time.Duration) *AuditConsumerBuilder {
	b.sessionLimit = value
	return b
}

// Build creates a consumer that persists audit records using its database pool.
func (b *AuditConsumerBuilder) Build() (AuditConsumer, error) {
	switch {
	case b.logger == nil:
		return nil, errors.New("logger is mandatory")
	case b.pool == nil:
		return nil, errors.New("database connection pool is mandatory")
	case b.config == nil:
		return nil, errors.New("kafka configuration is mandatory")
	case len(b.brokers) == 0:
		return nil, errors.New("kafka brokers are mandatory")
	case b.topicDiscoveryBackoff <= 0:
		return nil, errors.New("topic discovery backoff must be positive")
	case b.sessionLimit <= 0:
		return nil, errors.New("consumer session limit must be positive")
	}
	if b.topicPrefix == "" {
		return nil, errors.New("audit topic prefix is mandatory")
	}
	if b.groupID == "" {
		return nil, errors.New("kafka consumer group ID is mandatory")
	}
	txManager, err := database.NewTxManager().
		SetLogger(b.logger).
		SetPool(b.pool).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create audit record transaction manager: %w", err)
	}
	tenancy := auditTenancyLogic{}
	recordDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
		SetLogger(b.logger).
		SetTableName("audit_records").
		SetTenancyLogic(tenancy).
		Build()
	if err != nil {
		return nil, fmt.Errorf("failed to create audit record DAO: %w", err)
	}
	return &auditConsumer{
		logger:                b.logger,
		recordDAO:             recordDAO,
		txManager:             txManager,
		kafkaBrokers:          append([]string(nil), b.brokers...),
		kafkaConfig:           b.config,
		topicPrefix:           b.topicPrefix,
		groupID:               b.groupID,
		topicDiscoveryBackoff: b.topicDiscoveryBackoff,
		sessionLimit:          b.sessionLimit,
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
	group, err := c.newConsumerGroup()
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
					slog.String("error_type", c.errorType(err)))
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
		topics, err := c.auditTopics(discoveryClient)
		if err != nil {
			c.logger.ErrorContext(ctx, "Failed to discover audit topics; retrying",
				slog.Any("error", err))
			if err := c.waitForTopicRefresh(ctx); err != nil {
				return nil
			}
			continue
		}
		if len(topics) == 0 {
			if err := c.waitForTopicRefresh(ctx); err != nil {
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
			if err := c.waitForTopicRefresh(ctx); err != nil {
				return nil
			}
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	return nil
}

func (c *auditConsumer) errorType(err error) string {
	if err == nil {
		return "unknown"
	}
	var consumerErr sarama.ConsumerError
	if errors.As(err, &consumerErr) {
		return "consumer"
	}
	return "other"
}

func (c *auditConsumer) waitForTopicRefresh(ctx context.Context) error {
	timer := time.NewTimer(c.topicDiscoveryBackoff)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c *auditConsumer) auditTopics(client sarama.Client) ([]string, error) {
	if err := client.RefreshMetadata(); err != nil {
		return nil, fmt.Errorf("failed to refresh Kafka metadata: %w", err)
	}
	allTopics, err := client.Topics()
	if err != nil {
		return nil, fmt.Errorf("failed to list Kafka topics: %w", err)
	}
	topics := make([]string, 0, len(allTopics))
	for _, topic := range allTopics {
		if strings.HasPrefix(topic, c.topicPrefix) && len(topic) > len(c.topicPrefix) {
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
	if err == nil || p.isAlreadyExists(err) {
		return nil
	}
	return fmt.Errorf("failed to persist audit record: %w", err)
}

func (p *auditPartitionProcessor) isAlreadyExists(err error) bool {
	var alreadyExists *dao.ErrAlreadyExists
	return errors.As(err, &alreadyExists) && alreadyExists.ConstraintName == "audit_records_pkey"
}

func (c *auditConsumer) newConsumerGroup() (sarama.ConsumerGroup, error) {
	groupConfig := *c.kafkaConfig
	groupConfig.Consumer.Group.Rebalance.GroupStrategies = []sarama.BalanceStrategy{sarama.NewBalanceStrategyRoundRobin()}
	groupConfig.Consumer.Offsets.Initial = sarama.OffsetOldest
	groupConfig.Consumer.Return.Errors = true
	return sarama.NewConsumerGroup(c.kafkaBrokers, c.groupID, &groupConfig)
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
