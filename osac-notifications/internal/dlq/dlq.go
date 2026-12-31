/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dlq

import (
	"context"
	"errors"
	"fmt"

	"github.com/IBM/sarama"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
)

const (
	headerReason = "osac-dlq-reason"
)

// Publisher writes rejected or permanently failed events to the tenant DLQ topic.
type Publisher interface {
	Publish(ctx context.Context, tenant string, payload []byte, reason string) error
}

// KafkaPublisher publishes rejected or permanently failed events to the
// tenant DLQ topic <prefix>dlq.<tenant>.
type KafkaPublisher struct {
	producer    sarama.SyncProducer
	topicPrefix string
}

// KafkaPublisherBuilder builds a KafkaPublisher.
type KafkaPublisherBuilder struct {
	producer    sarama.SyncProducer
	topicPrefix string
}

// NewKafkaPublisher creates a builder.
func NewKafkaPublisher() *KafkaPublisherBuilder {
	return &KafkaPublisherBuilder{}
}

// SetProducer sets the Kafka sync producer. This is mandatory.
func (b *KafkaPublisherBuilder) SetProducer(value sarama.SyncProducer) *KafkaPublisherBuilder {
	b.producer = value
	return b
}

// SetTopicPrefix sets the ingest topic prefix used to build DLQ topic names.
// This is mandatory and must end with a dot.
func (b *KafkaPublisherBuilder) SetTopicPrefix(value string) *KafkaPublisherBuilder {
	b.topicPrefix = value
	return b
}

// Build creates the publisher.
func (b *KafkaPublisherBuilder) Build() (*KafkaPublisher, error) {
	if b.producer == nil {
		return nil, errors.New("kafka producer is mandatory")
	}
	if err := cevent.ValidateTopicPrefix(b.topicPrefix); err != nil {
		return nil, err
	}
	return &KafkaPublisher{producer: b.producer, topicPrefix: b.topicPrefix}, nil
}

// topicFor returns the DLQ topic for a tenant.
func (p *KafkaPublisher) topicFor(tenant string) string {
	return p.topicPrefix + "dlq." + tenant
}

// Publish sends payload to the tenant DLQ topic with a reason header.
func (p *KafkaPublisher) Publish(ctx context.Context, tenant string, payload []byte, reason string) error {
	if p == nil || p.producer == nil {
		return fmt.Errorf("dlq publisher is not configured")
	}
	if tenant == "" {
		return fmt.Errorf("dlq tenant is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	msg := &sarama.ProducerMessage{
		Topic: p.topicFor(tenant),
		Value: sarama.ByteEncoder(payload),
		Headers: []sarama.RecordHeader{{
			Key:   []byte(headerReason),
			Value: []byte(reason),
		}},
	}
	_, _, err := p.producer.SendMessage(msg)
	if err != nil {
		return fmt.Errorf("publish dlq topic %s: %w", msg.Topic, err)
	}
	return nil
}

// Nop is a no-op publisher for tests.
type Nop struct{}

// Publish implements Publisher.
func (Nop) Publish(context.Context, string, []byte, string) error { return nil }
