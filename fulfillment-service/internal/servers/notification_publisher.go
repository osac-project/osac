/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
    "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/IBM/sarama"
)

const (
	// DefaultNotificationTopicPrefix is prepended to the tenant id for notification ingest topics.
	DefaultNotificationTopicPrefix = "osac.notifications."

	// notificationSource is the CloudEvent source grant-mapped to the v1 producer kinds.
	notificationSource = "osac-fulfillment"

	// CloudEvent severity attribute values (info | warning | critical).
	notificationSeverityInfo     = "info"
	notificationSeverityWarning  = "warning"
	notificationSeverityCritical = "critical"

	// CloudEvent kind attribute values. The kind is the <kind> segment of
	// osac.notification.<kind>.<name>.
	notificationKindEvent        = "event"
	notificationKindQuota        = "quota"
	notificationKindBilling      = "billing"
	notificationKindAnnouncement = "announcement"
)

// notificationProducerKinds are the kinds fulfillment may publish to Kafka
// ingest: the event-driven kinds its servers produce, plus the announcement
// kind a created master announcement enqueues.
var notificationProducerKinds = map[string]struct{}{
	notificationKindEvent:        {},
	notificationKindQuota:        {},
	notificationKindBilling:      {},
	notificationKindAnnouncement: {},
}

// notificationSender is the Kafka produce surface used by NotificationPublisher.
type notificationSender interface {
	SendMessage(msg *sarama.ProducerMessage) (partition int32, offset int64, err error)
}

// NotificationPublisher publishes CloudEvents to osac.notifications.<tenant>.
type NotificationPublisher struct {
	logger       *slog.Logger
	producer     notificationSender
	admin        topicAdmin
	topicPrefix  string
	retention    time.Duration
	knownTopics  map[string]struct{}
	knownTopicsM sync.Mutex
}

// NotificationPublisherBuilder builds a NotificationPublisher.
type NotificationPublisherBuilder struct {
	logger      *slog.Logger
	producer    notificationSender
	admin       topicAdmin
	topicPrefix string
	retention   time.Duration
}

// NewNotificationPublisher creates a builder.
func NewNotificationPublisher() *NotificationPublisherBuilder {
	return &NotificationPublisherBuilder{
		topicPrefix: DefaultNotificationTopicPrefix,
		retention:   DefaultTopicRetention,
	}
}

// SetLogger sets the logger.
func (b *NotificationPublisherBuilder) SetLogger(value *slog.Logger) *NotificationPublisherBuilder {
	b.logger = value
	return b
}

// SetProducer sets the Kafka sync producer (or test fake).
func (b *NotificationPublisherBuilder) SetProducer(value notificationSender) *NotificationPublisherBuilder {
	b.producer = value
	return b
}

// SetAdmin sets the Kafka admin used to ensure topics exist.
func (b *NotificationPublisherBuilder) SetAdmin(value topicAdmin) *NotificationPublisherBuilder {
	b.admin = value
	return b
}

// SetTopicPrefix sets the notification topic prefix.
func (b *NotificationPublisherBuilder) SetTopicPrefix(value string) *NotificationPublisherBuilder {
	b.topicPrefix = value
	return b
}

// SetTopicRetention sets retention for topics this publisher creates.
func (b *NotificationPublisherBuilder) SetTopicRetention(value time.Duration) *NotificationPublisherBuilder {
	b.retention = value
	return b
}

// Build creates the publisher.
func (b *NotificationPublisherBuilder) Build() (*NotificationPublisher, error) {
	if b.logger == nil {
		return nil, fmt.Errorf("logger is mandatory")
	}
	if b.producer == nil {
		return nil, fmt.Errorf("producer is mandatory")
	}
	if b.topicPrefix == "" {
		return nil, fmt.Errorf("topic prefix is mandatory")
	}
	return &NotificationPublisher{
		logger:      b.logger,
		producer:    b.producer,
		admin:       b.admin,
		topicPrefix: b.topicPrefix,
		retention:   b.retention,
		knownTopics: map[string]struct{}{},
	}, nil
}

// NotificationEvent is one CloudEvent to publish to a tenant notification topic.
type NotificationEvent struct {
	ID                 string
	Tenant             string
	Kind               string // event | quota | billing | announcement; empty defaults to event
	TypeName           string // <name> in osac.notification.<kind>.<name>
	Severity           string // info | warning | critical
	Time               time.Time
	MatchSubscriptions bool
	Title              string
	Description        string
	Recipients         []NotificationRecipient
	Details            map[string]string
	Resource           *NotificationResource
	Announcement       *notificationOutboxAnnouncement
}

// NotificationRecipient is an inbox target.
type NotificationRecipient struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// NotificationResource is an optional typed API object reference for CE data.resource.
// The arms every notification kind can carry are included: the lifecycle
// producers emit cluster, compute instance, and bare metal instance, and a
// master announcement can reference any object kind.
type NotificationResource struct {
	Cluster           *NotificationLocalRef `json:"cluster,omitempty"`
	ComputeInstance   *NotificationLocalRef `json:"compute_instance,omitempty"`
	BareMetalInstance *NotificationLocalRef `json:"bare_metal_instance,omitempty"`
	Subnet            *NotificationLocalRef `json:"subnet,omitempty"`
	VirtualNetwork    *NotificationLocalRef `json:"virtual_network,omitempty"`
	ExternalIP        *NotificationLocalRef `json:"external_ip,omitempty"`
}

// NotificationLocalRef is a local object reference: the object id and, when
// the reference carries it, the tenant of the referenced object. The tenant
// is empty when the event's tenant owns the referenced object, which is the
// case for every lifecycle producer.
type NotificationLocalRef struct {
	ID     string `json:"id"`
	Tenant string `json:"tenant,omitempty"`
}

// notificationCloudEvent is the Kafka CloudEvent JSON body for notification ingest.
type notificationCloudEvent struct {
	SpecVersion        string                `json:"specversion"`
	ID                 string                `json:"id"`
	Source             string                `json:"source"`
	Type               string                `json:"type"`
	Time               string                `json:"time"`
	DataContentType    string                `json:"datacontenttype"`
	OsacTenant         string                `json:"osactenant"`
	Kind               string                `json:"kind"`
	Severity           string                `json:"severity"`
	MatchSubscriptions bool                  `json:"osacmatchsubscriptions"`
	Data               notificationEventData `json:"data"`
}

type notificationEventData struct {
	Title        string                          `json:"title"`
	Description  string                          `json:"description,omitempty"`
	Recipients   []NotificationRecipient         `json:"recipients,omitempty"`
	Details      map[string]string               `json:"details,omitempty"`
	Resource     *NotificationResource           `json:"resource,omitempty"`
	Announcement *notificationOutboxAnnouncement `json:"announcement,omitempty"`
}

// Publish sends one notification CloudEvent.
func (p *NotificationPublisher) Publish(ctx context.Context, event NotificationEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if event.Tenant == "" {
		return fmt.Errorf("tenant is required")
	}
	if event.ID == "" {
		return fmt.Errorf("id is required")
	}
	if event.Title == "" {
		return fmt.Errorf("title is required")
	}
	if event.TypeName == "" {
		return fmt.Errorf("type name is required")
	}
	kind := event.Kind
	if kind == "" {
		kind = notificationKindEvent
	}
	if _, ok := notificationProducerKinds[kind]; !ok {
		return fmt.Errorf("unsupported notification kind %q", kind)
	}
	severity := event.Severity
	if severity == "" {
		severity = notificationSeverityInfo
	}
	switch severity {
	case notificationSeverityInfo, notificationSeverityWarning, notificationSeverityCritical:
	default:
		return fmt.Errorf("unsupported severity %q", severity)
	}
	when := event.Time
	if when.IsZero() {
		when = time.Now().UTC()
	}

	eventType := fmt.Sprintf("osac.notification.%s.%s", kind, event.TypeName)
	body := notificationCloudEvent{
		SpecVersion:        "1.0",
		ID:                 event.ID,
		Source:             notificationSource,
		Type:               eventType,
		Time:               when.UTC().Format(time.RFC3339Nano),
		DataContentType:    "application/json",
		OsacTenant:         event.Tenant,
		Kind:               kind,
		Severity:           severity,
		MatchSubscriptions: event.MatchSubscriptions,
		Data: notificationEventData{
			Title:        event.Title,
			Description:  event.Description,
			Recipients:   event.Recipients,
			Details:      event.Details,
			Resource:     event.Resource,
			Announcement: event.Announcement,
		},
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("marshal notification cloud event: %w", err)
	}

	topic := p.topicPrefix + event.Tenant
	if err := p.ensureTopic(ctx, topic); err != nil {
		return err
	}
	_, _, err = p.producer.SendMessage(&sarama.ProducerMessage{
		Topic: topic,
		Key:   sarama.StringEncoder(event.ID),
		Value: sarama.ByteEncoder(payload),
	})
	if err != nil {
		return fmt.Errorf("produce notification cloud event to %s: %w", topic, err)
	}
	p.logger.InfoContext(ctx, "Published notification CloudEvent",
		slog.String("topic", topic),
		slog.String("id", event.ID),
		slog.String("type", eventType),
	)
	return nil
}

func (p *NotificationPublisher) ensureTopic(ctx context.Context, topic string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.knownTopicsM.Lock()
	_, known := p.knownTopics[topic]
	p.knownTopicsM.Unlock()
	if known {
		return nil
	}
	if p.admin == nil {
		// Tests may omit admin when topics already exist.
		p.knownTopicsM.Lock()
		p.knownTopics[topic] = struct{}{}
		p.knownTopicsM.Unlock()
		return nil
	}

	helper := &EventPublisher{
		logger:              p.logger,
		kafkaTopicRetention: p.retention,
		publishedTopics:     map[string]bool{},
	}
	if err := helper.prepareTopic(ctx, p.admin, topic); err != nil {
		return fmt.Errorf("ensure notification topic %q: %w", topic, err)
	}
	p.knownTopicsM.Lock()
	p.knownTopics[topic] = struct{}{}
	p.knownTopicsM.Unlock()
	return nil
}
