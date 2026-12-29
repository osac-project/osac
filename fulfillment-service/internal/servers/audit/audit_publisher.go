/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/IBM/sarama"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/proto"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PublisherBuilder struct {
	registerer    prometheus.Registerer
	logger        *slog.Logger
	producer      auditProducer
	admin         topicAdmin
	topicPrefix   string
	queueCapacity int
	retryCount    int
	retryDelay    time.Duration
	retryCap      time.Duration
	drainTimeout  time.Duration
}

func NewPublisher() *PublisherBuilder {
	return &PublisherBuilder{topicPrefix: "osac.audit."}
}

func (b *PublisherBuilder) SetRegisterer(value prometheus.Registerer) *PublisherBuilder {
	b.registerer = value
	return b
}

func (b *PublisherBuilder) SetLogger(value *slog.Logger) *PublisherBuilder {
	b.logger = value
	return b
}

func (b *PublisherBuilder) SetProducer(value auditProducer) *PublisherBuilder {
	b.producer = value
	return b
}

func (b *PublisherBuilder) SetAdmin(value topicAdmin) *PublisherBuilder {
	b.admin = value
	return b
}

func (b *PublisherBuilder) SetTopicPrefix(value string) *PublisherBuilder {
	b.topicPrefix = value
	return b
}

func (b *PublisherBuilder) SetQueueCapacity(value int) *PublisherBuilder {
	b.queueCapacity = value
	return b
}

func (b *PublisherBuilder) SetRetryCount(value int) *PublisherBuilder {
	b.retryCount = value
	return b
}

func (b *PublisherBuilder) SetRetryDelay(value time.Duration) *PublisherBuilder {
	b.retryDelay = value
	return b
}

func (b *PublisherBuilder) SetRetryCap(value time.Duration) *PublisherBuilder {
	b.retryCap = value
	return b
}

func (b *PublisherBuilder) SetDrainTimeout(value time.Duration) *PublisherBuilder {
	b.drainTimeout = value
	return b
}

func (b *PublisherBuilder) Build() (*AsyncPublisher, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.producer == nil {
		return nil, errors.New("kafka producer is mandatory")
	}
	if b.admin == nil {
		return nil, errors.New("kafka admin is mandatory")
	}
	if b.topicPrefix == "" {
		return nil, errors.New("kafka topic prefix is mandatory")
	}
	if b.queueCapacity <= 0 {
		return nil, errors.New("publisher queue capacity must be greater than zero")
	}
	if b.retryCount < 0 {
		return nil, errors.New("publisher retry count must not be negative")
	}
	if b.retryDelay <= 0 {
		return nil, errors.New("publisher retry delay must be greater than zero")
	}
	if b.retryCap <= 0 {
		return nil, errors.New("publisher retry cap must be greater than zero")
	}
	if b.drainTimeout <= 0 {
		return nil, errors.New("publisher drain timeout must be greater than zero")
	}
	dropped := prometheus.NewCounter(prometheus.CounterOpts{
		Name: "audit_records_dropped_total",
		Help: "Audit records rejected at enqueue or lost after publication failed.",
	})
	if b.registerer != nil {
		if err := b.registerer.Register(dropped); err != nil {
			return nil, fmt.Errorf("register audit drop counter: %w", err)
		}
	}
	// The worker must remain usable for the service's entire lifetime. Close
	// starts the drain deadline and cancels this context when that deadline ends.
	closeCtx, closeCancel := context.WithCancel(context.Background())
	publisher := &AsyncPublisher{
		dropped:      dropped,
		logger:       b.logger,
		retryCount:   b.retryCount,
		retryDelay:   b.retryDelay,
		retryCap:     b.retryCap,
		drainTimeout: b.drainTimeout,
		producer:     b.producer,
		admin:        b.admin,
		topicPrefix:  b.topicPrefix,
		queue:        make(chan *privatev1.AuditRecord, b.queueCapacity),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
		closeCtx:     closeCtx,
		closeCancel:  closeCancel,
		topics:       map[string]struct{}{},
	}
	go publisher.run()
	return publisher, nil
}

// auditProducer is the context-aware Kafka send interface used by the audit publisher.
type auditProducer interface {
	SendMessageContext(context.Context, *sarama.ProducerMessage) (int32, int64, error)
}

type topicAdmin interface {
	CreateTopic(string, *sarama.TopicDetail, bool) error
	Close() error
}

type AsyncPublisher struct {
	dropped      prometheus.Counter
	logger       *slog.Logger
	retryCount   int
	retryDelay   time.Duration
	retryCap     time.Duration
	drainTimeout time.Duration
	producer     auditProducer
	admin        topicAdmin
	topicPrefix  string
	queue        chan *privatev1.AuditRecord
	stop         chan struct{}
	done         chan struct{}
	once         sync.Once
	closeCtx     context.Context
	closeCancel  context.CancelFunc
	mu           sync.Mutex
	stopping     bool
	topics       map[string]struct{}
}

func (p *AsyncPublisher) Enqueue(record *privatev1.AuditRecord) bool {
	if record == nil || record.GetMetadata() == nil || record.GetMetadata().GetTenant() == "" {
		p.dropped.Inc()
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopping {
		p.dropped.Inc()
		return false
	}
	select {
	case p.queue <- proto.Clone(record).(*privatev1.AuditRecord):
		return true
	default:
		p.dropped.Inc()
		return false
	}
}

func (p *AsyncPublisher) Close() error {
	p.once.Do(func() {
		p.mu.Lock()
		p.stopping = true
		close(p.stop)
		p.mu.Unlock()
	})
	timer := time.NewTimer(p.drainTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		p.closeCancel()
		return nil
	case <-timer.C:
		p.closeCancel()
		return errors.New("audit publisher drain timed out")
	}
}

func (p *AsyncPublisher) run() {
	defer close(p.done)
	for {
		select {
		case <-p.stop:
			for {
				select {
				case record := <-p.queue:
					p.publish(record)
				default:
					return
				}
			}
		case record := <-p.queue:
			p.publish(record)
		}
	}
}

func (p *AsyncPublisher) publish(record *privatev1.AuditRecord) {
	ctx := p.closeCtx
	topic := p.topicPrefix + record.GetMetadata().GetTenant()
	if err := p.ensureTopic(ctx, topic); err != nil {
		p.logError("ensure_topic", err)
		return
	}
	payload, err := proto.Marshal(record)
	if err != nil {
		p.logError("marshal", err)
		return
	}
	message := &sarama.ProducerMessage{
		Topic: topic,
		Key:   sarama.StringEncoder(record.GetId()),
		Value: sarama.ByteEncoder(payload),
	}
	for attempt := 0; attempt <= p.retryCount; attempt++ {
		if attempt > 0 {
			delay := p.retryDelay << (attempt - 1)
			if delay > p.retryCap {
				delay = p.retryCap
			}
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-p.stop:
				timer.Stop()
				// Preserve the accepted record during drain; its next send is
				// still bounded by the per-message context below.
			}
		}
		_, _, err = p.producer.SendMessageContext(ctx, message)
		if err == nil {
			return
		}
	}
	p.logError("publish", err)
}

func (p *AsyncPublisher) ensureTopic(ctx context.Context, topic string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := p.topics[topic]; ok {
		return nil
	}
	err := p.admin.CreateTopic(topic, &sarama.TopicDetail{
		NumPartitions:     1,
		ReplicationFactor: 1,
		ConfigEntries:     map[string]*string{"retention.ms": stringPointer("-1")},
	}, false)
	if err != nil && !errors.Is(err, sarama.ErrTopicAlreadyExists) {
		return err
	}
	// Do not send after the shutdown drain deadline has expired.
	if err := ctx.Err(); err != nil {
		return ctx.Err()
	}
	p.topics[topic] = struct{}{}
	return nil
}

func stringPointer(value string) *string { return &value }

func (p *AsyncPublisher) logError(operation string, err error) {
	p.dropped.Inc()
	p.logger.Error("audit Kafka operation failed",
		slog.String("operation", operation),
		slog.String("error_type", fmt.Sprintf("%T", err)))
}
