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
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/IBM/sarama"
	"github.com/gobuffalo/flect"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/decorators"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type eventPublisherTestQueryTracer struct {
	actorColumnCheckStarts chan struct{}
	fetchStarts            chan struct{}
	fetchSQL               string
}

func (t *eventPublisherTestQueryTracer) TraceQueryStart(
	ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData,
) context.Context {
	query := strings.TrimSpace(data.SQL)
	if strings.Contains(query, "information_schema.columns") && strings.Contains(query, "column_name = 'actor'") {
		select {
		case t.actorColumnCheckStarts <- struct{}{}:
		default:
		}
	}
	if query == strings.TrimSpace(t.fetchSQL) {
		select {
		case t.fetchStarts <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (*eventPublisherTestQueryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

var _ = Describe("Event publisher", Ordered, func() {
	var (
		kafkaBroker *kafka.Container
		kafkaConfig *sarama.Config
	)
	type consumedEvent struct {
		topic   string
		key     string
		headers []*sarama.RecordHeader
		event   *privatev1.Event
	}

	newTestEventPublisherWithBilling := func(
		pool *pgxpool.Pool, registry *prometheus.Registry, billingConfigured bool,
	) (*EventPublisher, error) {
		return NewEventPublisher().
			SetLogger(logger).
			SetDatabasePool(pool).
			SetKafkaConfig(kafkaConfig).
			SetKafkaBrokers(kafkaBroker.Brokers()).
			SetBillingConfigured(billingConfigured).
			SetMetricsRegisterer(registry).
			Build()
	}

	newTestEventPublisher := func(pool *pgxpool.Pool, registry *prometheus.Registry) (*EventPublisher, error) {
		return newTestEventPublisherWithBilling(pool, registry, false)
	}

	metricValue := func(registry *prometheus.Registry, name string) float64 {
		GinkgoHelper()
		families, err := registry.Gather()
		Expect(err).ToNot(HaveOccurred())
		for _, family := range families {
			if family.GetName() != name {
				continue
			}
			Expect(family.GetMetric()).To(HaveLen(1))
			metric := family.GetMetric()[0]
			if metric.GetCounter() != nil {
				return metric.GetCounter().GetValue()
			}
			Expect(metric.GetGauge()).ToNot(BeNil())
			return metric.GetGauge().GetValue()
		}
		// Counter vectors are absent from the registry until their first use.
		return 0
	}

	kafkaHasTopic := func(client sarama.Client, topic string) bool {
		ExpectWithOffset(1, client.RefreshMetadata()).To(Succeed())
		topics, err := client.Topics()
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		for _, name := range topics {
			if name == topic {
				return true
			}
		}
		return false
	}

	collectKafkaEvents := func(client sarama.Client, topic string, n int) []consumedEvent {
		consumer, err := sarama.NewConsumerFromClient(client)
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		defer func() {
			_ = consumer.Close()
		}()

		var partitionConsumer sarama.PartitionConsumer
		EventuallyWithOffset(1, func() error {
			if partitionConsumer != nil {
				_ = partitionConsumer.Close()
				partitionConsumer = nil
			}
			_ = client.RefreshMetadata(topic)
			var consumeErr error
			partitionConsumer, consumeErr = consumer.ConsumePartition(topic, 0, sarama.OffsetOldest)
			return consumeErr
		}).WithTimeout(15 * time.Second).WithPolling(100 * time.Millisecond).Should(Succeed())
		defer func() {
			if partitionConsumer != nil {
				_ = partitionConsumer.Close()
			}
		}()

		events := make([]consumedEvent, 0, n)
		EventuallyWithOffset(1, func() int {
			for {
				select {
				case message := <-partitionConsumer.Messages():
					event := &privatev1.Event{}
					ExpectWithOffset(2, proto.Unmarshal(message.Value, event)).To(Succeed())
					events = append(events, consumedEvent{
						topic:   message.Topic,
						key:     string(message.Key),
						headers: message.Headers,
						event:   event,
					})
				default:
					return len(events)
				}
			}
		}).WithTimeout(30 * time.Second).WithPolling(50 * time.Millisecond).Should(BeNumerically(">=", n))
		return events[:n]
	}

	startPublisher := func(pub *EventPublisher) (cancel context.CancelFunc, done <-chan error) {
		runCtx, cancel := context.WithCancel(context.Background())
		ch := make(chan error, 1)
		go func() {
			ch <- pub.Run(runCtx)
		}()
		return cancel, ch
	}

	stopPublisher := func(cancel context.CancelFunc, done <-chan error) {
		cancel()
		Eventually(done).WithTimeout(5 * time.Second).Should(Receive(MatchError(context.Canceled)))
	}

	notifyChanges := func(ctx context.Context, pool *pgxpool.Pool) {
		_, err := pool.Exec(ctx, "select pg_notify($1, 'test')", "changes")
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
	}

	BeforeAll(func() {
		var err error
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		kafkaBroker, err = kafka.NewContainer().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())
		err = kafkaBroker.Start(startCtx)
		Expect(err).ToNot(HaveOccurred())
		kafkaConfig, err = kafkaBroker.Config()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Minute)
			defer stopCancel()
			err := kafkaBroker.Stop(stopCtx)
			Expect(err).ToNot(HaveOccurred())
		})
	})

	BeforeEach(func() {
		// EventPublisher specs use dedicated database instances. End the suite transaction so it
		// cannot pin pg_snapshot_xmin and hide committed change rows from the drain query.
		if suiteTx != nil {
			err := suiteTx.End(ctx)
			Expect(err).ToNot(HaveOccurred())
			suiteTx = nil
		}
	})

	Describe("Creation", func() {
		It("Can be created when all the required parameters are set", func() {
			publisher, err := newTestEventPublisher(&pgxpool.Pool{}, prometheus.NewRegistry())
			Expect(err).ToNot(HaveOccurred())
			Expect(publisher).ToNot(BeNil())
			Expect(publisher.Close()).To(Succeed())
			Expect(publisher.Close()).To(Succeed())
		})

		It("Accepts a publish callback", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetPublishCallback(func(context.Context, *privatev1.Event) error {
					return nil
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(publisher).ToNot(BeNil())
			Expect(publisher.Close()).To(Succeed())
		})

		It("Can't be created without a logger", func() {
			publisher, err := NewEventPublisher().
				SetDatabasePool(&pgxpool.Pool{}).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created without a pool", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				Build()
			Expect(err).To(MatchError("database pool is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created without a Kafka configuration", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				Build()
			Expect(err).To(MatchError("kafka configuration is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created without Kafka bootstrap brokers", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetKafkaConfig(kafkaConfig).
				Build()
			Expect(err).To(MatchError("kafka brokers are mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with non-positive timeouts or batch size", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetListenWaitTimeout(0).
				Build()
			Expect(err).To(MatchError("listen wait timeout should be positive, but it is 0s"))
			Expect(publisher).To(BeNil())

			publisher, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetListenRetryInterval(0).
				Build()
			Expect(err).To(MatchError("listen retry interval should be positive, but it is 0s"))
			Expect(publisher).To(BeNil())

			publisher, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetBatchSize(0).
				Build()
			Expect(err).To(MatchError("batch size should be positive, but it is 0"))
			Expect(publisher).To(BeNil())

			publisher, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetMetricsInterval(0).
				Build()
			Expect(err).To(MatchError("metrics interval should be positive, but it is 0s"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with an empty topic prefix", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetKafkaTopicPrefix("").
				Build()
			Expect(err).To(MatchError("topic prefix is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Creates with any retention: negative and zero both mean indefinite", func() {
			// A negative duration is the spelled-out indefinite form, matching
			// the broker's own retention.ms = -1; the zero duration means it too.
			for _, retention := range []time.Duration{-time.Second, 0} {
				publisher, err := NewEventPublisher().
					SetLogger(logger).
					SetDatabasePool(&pgxpool.Pool{}).
					SetKafkaConfig(kafkaConfig).
					SetKafkaBrokers(kafkaBroker.Brokers()).
					SetKafkaTopicPrefix("osac.events.").
					SetKafkaTopicRetention(retention).
					Build()
				Expect(err).ToNot(HaveOccurred())
				Expect(publisher).ToNot(BeNil())
				Expect(publisher.retentionMS()).To(Equal("-1"))
				Expect(publisher.Close()).To(Succeed())
			}
		})

		It("Can't be created with an empty table", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetTable("").
				Build()
			Expect(err).To(MatchError("table is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with an empty channel", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetChannel("").
				Build()
			Expect(err).To(MatchError("channel is mandatory"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with an invalid table", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetTable("foo-bar").
				Build()
			Expect(err).To(MatchError("table 'foo-bar' should contain only letters, digits and underscores"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with an invalid channel", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetChannel("foo;bar").
				Build()
			Expect(err).To(MatchError("channel 'foo;bar' should contain only letters, digits and underscores"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with a table that starts with a digit", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetTable("1changes").
				Build()
			Expect(err).To(MatchError("table '1changes' should not start with a digit"))
			Expect(publisher).To(BeNil())
		})

		It("Can't be created with a channel that starts with a digit", func() {
			publisher, err := NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(&pgxpool.Pool{}).
				SetChannel("1changes").
				Build()
			Expect(err).To(MatchError("channel '1changes' should not start with a digit"))
			Expect(publisher).To(BeNil())
		})
	})

	DescribeTable(
		"maps billing state",
		func(billingConfigured, hasAssignment bool, connectionState, accountState string,
			want privatev1.TenantBillingState) {
			publisher := &EventPublisher{billingConfigured: billingConfigured}
			Expect(publisher.billingStateForAssignment(hasAssignment, connectionState, accountState)).
				To(Equal(want))
		},
		Entry("pending with billing off", false, true,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING.String(), "",
			privatev1.TenantBillingState_TENANT_BILLING_STATE_PENDING),
		Entry("connected and active with billing off", false, true,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED.String(),
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE.String(),
			privatev1.TenantBillingState_TENANT_BILLING_STATE_CONNECTED),
		Entry("connected and inactive with billing off", false, true,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED.String(),
			privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_INACTIVE.String(),
			privatev1.TenantBillingState_TENANT_BILLING_STATE_ACCOUNT_INACTIVE),
		Entry("failed with billing off", false, true,
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_FAILED.String(), "",
			privatev1.TenantBillingState_TENANT_BILLING_STATE_FAILED),
		Entry("unset connection state", true, true, "", "",
			privatev1.TenantBillingState_TENANT_BILLING_STATE_UNSPECIFIED),
		Entry("no assignment with billing configured", true, false, "", "",
			privatev1.TenantBillingState_TENANT_BILLING_STATE_NOT_ASSIGNED),
		Entry("no assignment without billing configured", false, false, "", "",
			privatev1.TenantBillingState_TENANT_BILLING_STATE_BILLING_NOT_CONFIGURED),
	)

	Describe("Encode change event", func() {
		var (
			encodeCtx context.Context
			pool      *pgxpool.Pool
			client    sarama.Client
			registry  *prometheus.Registry
			pub       *EventPublisher
		)

		BeforeEach(func() {
			var err error
			encodeCtx = context.Background()

			db, err := server.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(db.Close)

			pool, err = db.Pool(encodeCtx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)

			config, err := kafkaBroker.Config()
			Expect(err).ToNot(HaveOccurred())
			client, err = sarama.NewClient([]string{kafkaBroker.Brokers()}, config)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(client.Close)

			registry = prometheus.NewRegistry()
			pub, err = newTestEventPublisher(pool, registry)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)
		})

		insertChange := func(table, tenant, objectID, data string) string {
			if data == "" {
				data = fmt.Sprintf(
					`{"id": %q, "tenant": %q}`,
					objectID,
					tenant,
				)
			}
			var changeID string
			query := `
				insert into changes ("table", op, data)
				values ($1, 'INSERT', $2::jsonb)
				returning id
			`
			err := pool.QueryRow(encodeCtx, query, table, data).Scan(&changeID)
			Expect(err).ToNot(HaveOccurred())
			return changeID
		}

		insertChangeWithActor := func(table, tenant, objectID, data, actor string) string {
			if data == "" {
				data = fmt.Sprintf(`{"id":%q,"tenant":%q}`, objectID, tenant)
			}
			var changeID string
			err := pool.QueryRow(encodeCtx, `
				insert into changes ("table", op, data, actor)
				values ($1, 'INSERT', $2::jsonb, $3::jsonb)
				returning id
			`, table, data, actor).Scan(&changeID)
			Expect(err).ToNot(HaveOccurred())
			return changeID
		}

		It("Decodes scoped actors for every event payload without changing event metadata", func() {
			actorCases := []struct {
				name  string
				json  string
				check func(*privatev1.EventActor)
			}{
				{
					name: "user",
					json: `{"user":{"id":"user-1","name":"alice","project":"team-a","tenant":"tenant-a"}}`,
					check: func(actor *privatev1.EventActor) {
						Expect(actor.GetUser()).ToNot(BeNil())
						Expect(actor.GetUser().GetName()).To(Equal("alice"))
						Expect(actor.GetUser().GetProject()).To(Equal("team-a"))
						Expect(actor.GetUser().GetTenant()).To(Equal("tenant-a"))
					},
				},
				{
					name: "service account",
					json: `{"service_account":{"id":"sa-1","name":"controller","project":"platform","tenant":"system"}}`,
					check: func(actor *privatev1.EventActor) {
						Expect(actor.GetServiceAccount()).ToNot(BeNil())
						Expect(actor.GetServiceAccount().GetName()).To(Equal("controller"))
						Expect(actor.GetServiceAccount().GetProject()).To(Equal("platform"))
						Expect(actor.GetServiceAccount().GetTenant()).To(Equal("system"))
					},
				},
			}

			for table, payloadField := range pub.payloadFields {
				for _, actorCase := range actorCases {
					change := &eventPublisherChange{
						id:        "event-" + table,
						table:     table,
						op:        eventPublisherOpInsert,
						data:      []byte(`{"id":"object-1","name":"object-1","tenant":"system","data":{}}`),
						actor:     []byte(actorCase.json),
						timestamp: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
					}
					event, err := pub.convertChange(change)
					Expect(err).ToNot(HaveOccurred(), "payload table %s, actor %s", table, actorCase.name)
					Expect(event.GetId()).To(Equal(change.id))
					Expect(event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
					Expect(event.GetTimestamp().AsTime()).To(Equal(change.timestamp))
					Expect(event.ProtoReflect().WhichOneof(pub.payloadOneof)).To(Equal(payloadField))
					payload := event.ProtoReflect().Get(payloadField).Message().Interface().(objectIface)
					Expect(payload.GetId()).To(Equal("object-1"))
					Expect(payload.GetMetadata().GetTenant()).To(Equal("system"))
					actorCase.check(event.GetActor())
				}
			}

			change := &eventPublisherChange{
				id:        "event-without-actor",
				table:     "projects",
				op:        eventPublisherOpInsert,
				data:      []byte(`{"id":"object-1","tenant":"system"}`),
				timestamp: time.Now(),
			}
			event, err := pub.convertChange(change)
			Expect(err).ToNot(HaveOccurred())
			Expect(event.GetActor()).To(BeNil())
		})

		It("does not publish account-use grants to the tenant topic", func() {
			tenant := "acme-" + uuid.New()
			insertChange("role_bindings", tenant, "use", fmt.Sprintf(`{
				"id":"use","tenant":%q,"data":{"spec":{"account_use":{"subject":"provider"}}}
			}`, tenant))
			ordinary := insertChange("role_bindings", tenant, "ordinary", "")
			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			events := collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, 1)
			Expect(events[0].event.GetId()).To(Equal(ordinary))
			Expect(metricValue(registry, "event_publish_errors_total")).To(BeZero())
		})

		It("Serializes a private Event from the change row", func() {
			tenant := "acme-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			changeID := insertChange("projects", tenant, "p-1", fmt.Sprintf(`{
				"id": "p-1",
				"name": "p-1",
				"tenant": %q,
				"data": {"spec":{"title":"Acme"}}
			}`, tenant))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("p-1"))
			Expect(events[0].event.GetId()).To(Equal(changeID))
			Expect(events[0].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[0].event.GetProject()).ToNot(BeNil())
			Expect(events[0].event.GetProject().GetId()).To(Equal("p-1"))
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(events[0].event.GetProject().GetSpec().GetTitle()).To(Equal("Acme"))
		})

		It("Uses SQL metadata in service account events and ignores unpersisted metadata", func() {
			tenant := "machines-" + uuid.New()
			insertChange("service_accounts", tenant, "sa-1", fmt.Sprintf(`{
				"id": "sa-1", "name": "robot", "tenant": %q,
				"data": {"metadata":{"tenant":"forged"},
				         "client_secret":"event-secret-marker"}
			}`, tenant))
			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			events := collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, 1)
			account := events[0].event.GetServiceAccount()
			Expect(account).ToNot(BeNil())
			Expect(account.GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(account.GetMetadata().GetName()).To(Equal("robot"))
			payload, err := protojson.Marshal(events[0].event)
			Expect(err).ToNot(HaveOccurred())
			Expect(string(payload)).ToNot(ContainSubstring("event-secret-marker"))
		})

		It("Publishes a worker's owner-reference attribution on the tenant's topic", func() {
			tenant := "workers-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			changeID := insertChange("bare_metal_instances", tenant, "w-1", fmt.Sprintf(`{
				"id": "w-1",
				"name": "w-1",
				"tenant": %q,
				"project": "web",
				"data": {
					"spec": {"ssh_key": {"id": "w-1-key"}},
					"status": {"cluster": {"id": "c-1"}, "node_set": "compute"}
				}
			}`, tenant))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].event.GetId()).To(Equal(changeID))
			Expect(events[0].event.GetBareMetalInstance()).ToNot(BeNil())
			Expect(events[0].event.GetBareMetalInstance().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(events[0].event.GetBareMetalInstance().GetMetadata().GetProject()).To(Equal("web"))
			Expect(events[0].event.GetBareMetalInstance().GetStatus().GetCluster().GetId()).To(Equal("c-1"))
			Expect(events[0].event.GetBareMetalInstance().GetStatus().GetNodeSet()).To(Equal("compute"))
		})

		It("Publishes a signal change from an object row", func() {
			tenant := "signal-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			var changeID string
			err := pool.QueryRow(encodeCtx, `
				insert into changes ("table", op, data)
				values ('projects', $1, $2::jsonb)
				returning id
			`, "SIGNAL", fmt.Sprintf(`{
				"id": "p-signal",
				"name": "p-signal",
				"tenant": %q,
				"version": 1,
				"data": {"spec":{"title":"Signaled"}}
			}`, tenant)).Scan(&changeID)
			Expect(err).ToNot(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("p-signal"))
			Expect(events[0].event.GetId()).To(Equal(changeID))
			Expect(events[0].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_SIGNALED))
			Expect(events[0].event.GetProject().GetId()).To(Equal("p-signal"))
			Expect(events[0].event.GetProject().GetMetadata().GetVersion()).To(Equal(int32(1)))
			Expect(events[0].event.GetProject().GetSpec().GetTitle()).To(Equal("Signaled"))
		})

		It("Redacts secret data before publishing", func() {
			tenant := "secret-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			payload, err := protojson.Marshal(privatev1.Secret_builder{
				Data: map[string][]byte{
					"password": []byte("super-secret"),
				},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			changeID := insertChangeWithActor("secrets", tenant, "s-1", fmt.Sprintf(`{
				"id": "s-1",
				"name": "s-1",
				"tenant": %q,
				"data": %s
			}`, tenant, payload), `{"service_account":{"name":"redactor","project":"platform","tenant":"system"}}`)

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].event.GetSecret()).ToNot(BeNil())
			Expect(events[0].event.GetSecret().GetId()).To(Equal("s-1"))
			Expect(events[0].event.GetSecret().GetData()).To(BeEmpty())
			Expect(events[0].event.GetId()).To(Equal(changeID))
			Expect(events[0].event.GetActor().GetServiceAccount().GetName()).To(Equal("redactor"))
		})

		It("Redacts hub kubeconfig before publishing", func() {
			tenant := "hub-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			payload, err := protojson.Marshal(privatev1.Hub_builder{
				Spec: privatev1.HubSpec_builder{
					Kubeconfig: []byte("my-kubeconfig"),
					Namespace:  "clusters",
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			insertChange("hubs", tenant, "h-1", fmt.Sprintf(`{
				"id": "h-1",
				"name": "h-1",
				"tenant": %q,
				"data": %s
			}`, tenant, payload))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].event.GetHub()).ToNot(BeNil())
			Expect(events[0].event.GetHub().GetId()).To(Equal("h-1"))
			Expect(events[0].event.GetHub().GetSpec().GetKubeconfig()).To(BeEmpty())
			Expect(events[0].event.GetHub().GetSpec().GetNamespace()).To(Equal("clusters"))
		})

		It("Redacts storage backend password before publishing", func() {
			tenant := "storage-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			payload, err := protojson.Marshal(privatev1.StorageBackend_builder{
				Spec: privatev1.StorageBackendSpec_builder{
					Provider: "vast",
					Endpoint: "https://storage.example",
					Credentials: privatev1.StorageBackendCredentials_builder{
						Username: "admin",
						Password: "s3cret",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			insertChange("storage_backends", tenant, "sb-1", fmt.Sprintf(`{
				"id": "sb-1",
				"name": "sb-1",
				"tenant": %q,
				"data": %s
			}`, tenant, payload))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].event.GetStorageBackend()).ToNot(BeNil())
			Expect(events[0].event.GetStorageBackend().GetId()).To(Equal("sb-1"))
			Expect(events[0].event.GetStorageBackend().GetSpec().GetCredentials().GetUsername()).To(Equal("admin"))
			Expect(events[0].event.GetStorageBackend().GetSpec().GetCredentials().GetPassword()).To(BeEmpty())
		})

		It("Redacts user credentials before publishing", func() {
			tenant := "user-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			payload, err := protojson.Marshal(privatev1.User_builder{
				Spec: privatev1.UserSpec_builder{
					Credentials: privatev1.UserCredentials_builder{
						Password:          proto.String("super-secret"),
						TemporaryPassword: true,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			insertChange("users", tenant, "u-1", fmt.Sprintf(`{
				"id": "u-1",
				"name": "u-1",
				"tenant": %q,
				"data": %s
			}`, tenant, payload))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].event.GetUser()).ToNot(BeNil())
			Expect(events[0].event.GetUser().GetId()).To(Equal("u-1"))
			Expect(events[0].event.GetUser().GetSpec().GetCredentials()).To(BeNil())
		})

		It("Copies the tenant spec billing id onto events", func() {
			withID := "billing-" + uuid.New()
			withoutRow := "plain-" + uuid.New()
			withoutID := "empty-" + uuid.New()
			_, err := pool.Exec(encodeCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values
					($1, $1, $1, 'system', '{"spec":{"external_billing_id":"acct-1"}}'),
					($2, $2, $2, 'system', '{}')
			`, withID, withoutID)
			Expect(err).NotTo(HaveOccurred())
			insertChange("projects", withID, "p-1", "")
			insertChange("projects", withID, "p-2", "")
			insertChange("projects", withoutRow, "p-3", "")
			insertChange("projects", withoutID, "p-4", "")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			// The tenant insert fires create_default_project and is itself a tracked
			// change, so the topic carries the default project create, the tenant
			// create, p-1 and p-2. All use the tenant's current billing id.
			stamped := collectKafkaEvents(client, DefaultEventTopicPrefix+withID, 4)
			Expect(stamped).To(HaveLen(4))
			for _, got := range stamped {
				Expect(got.event.GetExternalBillingId()).To(Equal("acct-1"))
			}
			// A tenant insert also creates its default project, so the topic carries
			// that project create plus the tenant create and p-4.
			for tenant, count := range map[string]int{withoutRow: 1, withoutID: 3} {
				for _, got := range collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, count) {
					Expect(got.event.HasExternalBillingId()).To(BeFalse())
				}
			}
		})

		It("Copies a deleted tenant's spec billing id onto events", func() {
			tenant := "deleted-" + uuid.New()
			_, err := pool.Exec(encodeCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{"spec":{"external_billing_id":"acct-gone"}}')
			`, tenant)
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `
				insert into projects (id, name, tenant, project, creator, data)
				values ($1, 'p-kept', $2, ''::ltree, 'system', '{}')
			`, uuid.New(), tenant)
			Expect(err).NotTo(HaveOccurred())

			// Delete the projects and then the tenant, the order the tenants server uses.
			// The tenant row is gone when the publisher runs, so its delete change is
			// the fallback source for the billing id.
			_, err = pool.Exec(encodeCtx, `delete from projects where tenant = $1`, tenant)
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `delete from tenants where name = $1`, tenant)
			Expect(err).NotTo(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			// The tenant insert also creates the default project, so both projects and
			// the tenant produce a create and a delete, six events in one batch.
			events := collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, 6)
			Expect(events).To(HaveLen(6))
			for _, got := range events {
				Expect(got.event.GetExternalBillingId()).To(Equal("acct-gone"))
			}

			// The tenant delete event is the one whose id has no other source, because
			// the tenant row is gone when the publisher runs.
			var tenantDelete *privatev1.Event
			for _, got := range events {
				if got.event.GetTenant() != nil &&
					got.event.GetType() == privatev1.EventType_EVENT_TYPE_OBJECT_DELETED {
					tenantDelete = got.event
				}
			}
			Expect(tenantDelete).NotTo(BeNil())
			Expect(tenantDelete.GetExternalBillingId()).To(Equal("acct-gone"))
		})

		publishAssignmentChange := func(accountState string, want privatev1.TenantBillingState) {
			tenant := "assignment-event-" + uuid.New()
			accountID := "account-" + uuid.New()
			assignmentID := "assignment-" + uuid.New()
			_, err := pool.Exec(encodeCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{"spec":{"external_billing_id":"acct-live"}}')
			`, tenant)
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `
				insert into billing_accounts (id, name, tenant, creator, data)
				values ($1, 'ba-' || left(encode(sha256(convert_to($1, 'UTF8')), 'hex'), 60),
					'system', 'system', jsonb_build_object(
						'spec', '{}'::jsonb,
						'status', jsonb_build_object(
							'provider_key', 'm360', 'provider_account_reference', $1,
							'state', $2::text,
							'state_observation_timestamp', '2026-03-01T00:00:00Z')))
			`, accountID, accountState)
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `
				insert into tenant_billing_assignments (id, name, tenant, creator, annotations, data)
				values ($1, $1, $2, 'system', jsonb_build_object('osac.openshift.io/tenant', $2::text),
					jsonb_build_object(
						'spec', jsonb_build_object('billing_account', jsonb_build_object(
							'id', $3::text, 'name', 'ba-' || left(encode(sha256(convert_to($3::text, 'UTF8')), 'hex'), 60))),
						'status', jsonb_build_object(
							'connection_state', 'TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED',
							'effective_from_timestamp', '2026-03-01T00:00:00Z')))
			`, assignmentID, tenant, accountID)
			Expect(err).NotTo(HaveOccurred())

			// Publish only the assignment outbox rows inserted below.
			_, err = pool.Exec(encodeCtx, "truncate changes")
			Expect(err).NotTo(HaveOccurred())
			var changeID string
			err = pool.QueryRow(encodeCtx, `
				insert into changes ("table", op, data)
				values ('tenant_billing_assignments', 'INSERT', jsonb_build_object(
					'id', $2::text, 'name', $2::text, 'tenant', $1::text, 'data', '{}'::jsonb))
				returning id
			`, tenant, assignmentID).Scan(&changeID)
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `
				insert into changes ("table", op, data)
				values ('tenant_billing_assignments', 'UPDATE',
					jsonb_build_object('id', 'missing', 'tenant', $1::text, 'data', '{}'::jsonb))
			`, "missing-tenant-"+uuid.New())
			Expect(err).NotTo(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, 1)
			event := events[0].event
			Expect(event.GetId()).To(Equal(changeID))
			Expect(event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED))
			Expect(event.GetTenant()).NotTo(BeNil())
			Expect(event.GetTenant().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(event.GetTenant().GetSpec().GetExternalBillingId()).To(Equal("acct-live"))
			Expect(event.GetExternalBillingId()).To(Equal("acct-live"))
			Expect(event.GetBillingState()).To(Equal(want))
			Eventually(func() int {
				var count int
				Expect(pool.QueryRow(encodeCtx, "select count(*) from changes").Scan(&count)).To(Succeed())
				return count
			}).WithTimeout(5 * time.Second).Should(BeZero())
		}

		It("publishes CONNECTED for a connected assignment to an active account", func() {
			publishAssignmentChange("BILLING_ACCOUNT_STATE_ACTIVE", privatev1.TenantBillingState_TENANT_BILLING_STATE_CONNECTED)
		})

		It("publishes ACCOUNT_INACTIVE for a connected assignment to an inactive account", func() {
			publishAssignmentChange("BILLING_ACCOUNT_STATE_INACTIVE", privatev1.TenantBillingState_TENANT_BILLING_STATE_ACCOUNT_INACTIVE)
		})

		It("publishes NOT_ASSIGNED for a tenant token with no assignment when billing is configured", func() {
			tenant := "not-assigned-" + uuid.New()
			_, err := pool.Exec(encodeCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{"spec":{"external_billing_id":"acct-manual"}}')
			`, tenant)
			Expect(err).NotTo(HaveOccurred())
			insertChange("projects", tenant, "p-1", "")

			billingPub, err := newTestEventPublisherWithBilling(pool, prometheus.NewRegistry(), true)
			Expect(err).NotTo(HaveOccurred())
			cancel, done := startPublisher(billingPub)
			defer stopPublisher(cancel, done)

			for _, got := range collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, 3) {
				Expect(got.event.GetBillingState()).To(Equal(privatev1.TenantBillingState_TENANT_BILLING_STATE_NOT_ASSIGNED))
			}
		})

		It("Deletes an assignment change when its tenant no longer exists", func() {
			tenant := "missing-assignment-tenant-" + uuid.New()
			assignmentID := "assignment-" + uuid.New()
			_, err := pool.Exec(encodeCtx, "truncate changes")
			Expect(err).NotTo(HaveOccurred())
			_, err = pool.Exec(encodeCtx, `
				insert into changes ("table", op, data)
				values ('tenant_billing_assignments', 'INSERT', jsonb_build_object(
					'id', $2::text, 'name', $2::text, 'tenant', $1::text, 'data', '{}'::jsonb))
			`, tenant, assignmentID)
			Expect(err).NotTo(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, DefaultEventTopicPrefix+tenant)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(func() int {
				var count int
				Expect(pool.QueryRow(encodeCtx, "select count(*) from changes").Scan(&count)).To(Succeed())
				return count
			}).WithTimeout(5 * time.Second).Should(BeZero())
			Expect(metricValue(registry, "event_publish_errors_total")).To(BeZero())
		})

		It("Maps each Event payload type to a unique table name", func() {
			tenant := "map-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			var event *privatev1.Event
			oneof := event.ProtoReflect().Descriptor().Oneofs().ByName("payload")
			Expect(oneof).ToNot(BeNil())

			tables := map[string]struct{}{}
			for i := range oneof.Fields().Len() {
				field := oneof.Fields().Get(i)
				Expect(field.Message()).ToNot(BeNil())
				table := flect.Pluralize(string(field.Name()))
				Expect(tables).ToNot(HaveKey(table))
				tables[table] = struct{}{}
				insertChange(table, tenant, string(field.Name()), "")
			}

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, oneof.Fields().Len())
			published := map[string]*privatev1.Event{}
			for _, item := range events {
				published[item.key] = item.event
			}
			for i := range oneof.Fields().Len() {
				field := oneof.Fields().Get(i)
				encoded := published[string(field.Name())]
				Expect(encoded).ToNot(BeNil())
				Expect(encoded.ProtoReflect().WhichOneof(oneof)).To(Equal(field))
			}
		})

		It("Maps table names using the DAO pluralization convention", func() {
			tenant := "dao-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			insertChange("network_classes", tenant, "nc-1", "")
			insertChange("external_ips", tenant, "ip-1", "")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 2)
			byID := map[string]*privatev1.Event{}
			for _, item := range events {
				byID[item.key] = item.event
			}
			Expect(byID["nc-1"].GetNetworkClass().GetId()).To(Equal("nc-1"))
			Expect(byID["ip-1"].GetExternalIp().GetId()).To(Equal("ip-1"))
		})

		It("Does not publish a row with invalid object data", func() {
			tenant := "baddata-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			insertChange("projects", tenant, "p-1", fmt.Sprintf(
				`{"id":"p-1","tenant":%q,"data":[]}`,
				tenant,
			))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, topic)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(func() int {
				var count int
				err := pool.QueryRow(encodeCtx, "select count(*) from changes").Scan(&count)
				Expect(err).ToNot(HaveOccurred())
				return count
			}).WithTimeout(5 * time.Second).Should(Equal(0))
			Expect(metricValue(registry, "event_publish_errors_total")).To(Equal(float64(1)))
		})

		It("Does not publish a row that has an empty tenant", func() {
			topic := DefaultEventTopicPrefix
			_, err := pool.Exec(encodeCtx, `
				insert into changes ("table", op, data)
				values ('projects', 'INSERT', '{"id": "p-1"}'::jsonb)
			`)
			Expect(err).ToNot(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, topic)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(func() int {
				var count int
				err := pool.QueryRow(encodeCtx, "select count(*) from changes").Scan(&count)
				Expect(err).ToNot(HaveOccurred())
				return count
			}).WithTimeout(5 * time.Second).Should(Equal(0))
			Expect(metricValue(registry, "event_publish_errors_total")).To(Equal(float64(1)))
		})
	})

	Describe("Wait for changes table", func() {
		var (
			waitCtx context.Context
			pool    *pgxpool.Pool
			client  sarama.Client
			pub     *EventPublisher
		)

		BeforeEach(func() {
			var err error
			waitCtx = context.Background()

			db, err := server.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(db.Close)

			pool, err = db.Pool(waitCtx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)

			config, err := kafkaBroker.Config()
			Expect(err).ToNot(HaveOccurred())
			client, err = sarama.NewClient([]string{kafkaBroker.Brokers()}, config)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(client.Close)

			pub, err = newTestEventPublisher(pool, prometheus.NewRegistry())
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)
		})

		insertProjectChange := func(tenant, objectID string) {
			_, err := pool.Exec(waitCtx, `
				insert into changes ("table", op, data)
				values (
					'projects',
					'INSERT',
					jsonb_build_object(
						'id', $2::text,
						'tenant', $1::text
					)
				)
			`, tenant, objectID)
			Expect(err).ToNot(HaveOccurred())
		}

		createChangesTable := func() {
			_, err := pool.Exec(waitCtx, `
				create table changes (
					id uuid primary key default uuidv7(),
					"table" text not null,
					op text not null,
					data jsonb not null,
					actor jsonb,
					"timestamp" timestamptz not null default now()
				)
			`)
			Expect(err).ToNot(HaveOccurred())
		}

		createChangesTableWithoutActor := func() {
			_, err := pool.Exec(waitCtx, `
				create table changes (
					id uuid primary key default uuidv7(),
					"table" text not null,
					op text not null,
					data jsonb not null,
					"timestamp" timestamptz not null default now()
				)
			`)
			Expect(err).ToNot(HaveOccurred())
		}

		It("Starts publishing immediately when the table exists", func() {
			tenant := "wait-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			insertProjectChange(tenant, "p-1")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("p-1"))
		})

		It("Waits until the table is created", func() {
			tenant := "waitcreate-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			_, err := pool.Exec(waitCtx, "drop table changes")
			Expect(err).ToNot(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(done, "50ms").ShouldNot(Receive())

			createChangesTable()
			insertProjectChange(tenant, "p-1")
			notifyChanges(waitCtx, pool)

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("p-1"))
		})

		It("Waits for the actor column before starting publisher loops", func() {
			tenant := "waitactor-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			_, err := pool.Exec(waitCtx, "drop table changes")
			Expect(err).ToNot(HaveOccurred())
			createChangesTableWithoutActor()
			insertProjectChange(tenant, "p-1")

			tracer := &eventPublisherTestQueryTracer{
				actorColumnCheckStarts: make(chan struct{}, 10),
				fetchStarts:            make(chan struct{}, 10),
				fetchSQL:               pub.fetchSQL,
			}
			poolConfig, err := pgxpool.ParseConfig(pool.Config().ConnString())
			Expect(err).ToNot(HaveOccurred())
			poolConfig.ConnConfig.Tracer = tracer
			tracedPool, err := pgxpool.NewWithConfig(waitCtx, poolConfig)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(tracedPool.Close)
			tracedPublisher, err := newTestEventPublisher(tracedPool, prometheus.NewRegistry())
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(tracedPublisher.Close)

			cancel, done := startPublisher(tracedPublisher)
			defer stopPublisher(cancel, done)
			Eventually(tracer.actorColumnCheckStarts).WithTimeout(5 * time.Second).Should(Receive())
			Consistently(tracer.fetchStarts).WithTimeout(300 * time.Millisecond).ShouldNot(Receive())

			_, err = pool.Exec(waitCtx, "alter table changes add column actor jsonb")
			Expect(err).ToNot(HaveOccurred())
			Eventually(tracer.fetchStarts).WithTimeout(5 * time.Second).Should(Receive())
			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("p-1"))
			Expect(events[0].event.GetActor()).To(BeNil())
		})

		It("Returns when the context is canceled", func() {
			_, err := pool.Exec(waitCtx, "drop table changes")
			Expect(err).ToNot(HaveOccurred())

			canceled, cancel := context.WithCancel(waitCtx)
			cancel()

			err = pub.Run(canceled)
			Expect(err).To(MatchError(context.Canceled))
		})
	})

	Describe("Drain", func() {
		var (
			drainCtx context.Context
			pool     *pgxpool.Pool
			client   sarama.Client
			registry *prometheus.Registry
			pub      *EventPublisher
		)

		BeforeEach(func() {
			var err error
			drainCtx = context.Background()

			db, err := server.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(db.Close)

			pool, err = db.Pool(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)
			_, err = pool.Exec(drainCtx, "truncate changes")
			Expect(err).ToNot(HaveOccurred())

			config, err := kafkaBroker.Config()
			Expect(err).ToNot(HaveOccurred())
			client, err = sarama.NewClient([]string{kafkaBroker.Brokers()}, config)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(client.Close)

			registry = prometheus.NewRegistry()
			pub, err = newTestEventPublisher(pool, registry)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)
		})

		insertChange := func(tenant, objectID, op string) string {
			var id string
			err := pool.QueryRow(drainCtx, `
				insert into changes ("table", op, data)
				values (
					'projects',
					$3::text,
					jsonb_build_object(
						'id', $2::text,
						'tenant', $1::text
					)
				)
				returning id
			`, tenant, objectID, op).Scan(&id)
			Expect(err).ToNot(HaveOccurred())
			return id
		}

		insertChangeWithActor := func(tenant, objectID, op string, actor any) string {
			var id string
			err := pool.QueryRow(drainCtx, `
				insert into changes ("table", op, data, actor)
				values (
					'projects',
					$3::text,
					jsonb_build_object('id', $2::text, 'tenant', $1::text),
					$4::jsonb
				)
				returning id
			`, tenant, objectID, op, actor).Scan(&id)
			Expect(err).ToNot(HaveOccurred())
			return id
		}

		countChanges := func() int {
			var count int
			err := pool.QueryRow(drainCtx, "select count(*) from changes").Scan(&count)
			Expect(err).ToNot(HaveOccurred())
			return count
		}

		drainPendingChanges := func() {
			for {
				more, err := pub.drain(drainCtx)
				Expect(err).ToNot(HaveOccurred())
				if !more {
					return
				}
			}
		}

		Describe("Topic creation", func() {
			It("Publishes to new topics and reuses them for later events", func() {
				tenant := "topics-" + uuid.New()
				otherTenant := "topics-" + uuid.New()
				topic := DefaultEventTopicPrefix + tenant
				otherTopic := DefaultEventTopicPrefix + otherTenant
				Expect(kafkaHasTopic(client, topic)).To(BeFalse())
				Expect(kafkaHasTopic(client, otherTopic)).To(BeFalse())
				insertChange(tenant, "obj-1", "INSERT")
				insertChange(otherTenant, "obj-2", "INSERT")
				cancel, done := startPublisher(pub)
				defer stopPublisher(cancel, done)
				Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())

				insertChange(tenant, "obj-3", "UPDATE")
				insertChange(otherTenant, "obj-4", "UPDATE")
				notifyChanges(drainCtx, pool)
				Eventually(countChanges).WithTimeout(10 * time.Second).Should(BeZero())
				events := collectKafkaEvents(client, topic, 2)
				Expect(events[0].key).To(Equal("obj-1"))
				Expect(events[1].key).To(Equal("obj-3"))
				otherEvents := collectKafkaEvents(client, otherTopic, 2)
				Expect(otherEvents[0].key).To(Equal("obj-2"))
				Expect(otherEvents[1].key).To(Equal("obj-4"))
			})

			It("Publishes to an existing topic after restart", func() {
				tenant := "existing-" + uuid.New()
				topic := DefaultEventTopicPrefix + tenant
				insertChange(tenant, "obj-1", "INSERT")
				func() {
					cancel, done := startPublisher(pub)
					defer stopPublisher(cancel, done)
					Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
				}()
				Expect(pub.Close()).To(Succeed())

				var err error
				pub, err = newTestEventPublisher(pool, prometheus.NewRegistry())
				Expect(err).ToNot(HaveOccurred())
				DeferCleanup(pub.Close)
				insertChange(tenant, "obj-2", "INSERT")
				cancel, done := startPublisher(pub)
				defer stopPublisher(cancel, done)
				Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
				events := collectKafkaEvents(client, topic, 2)
				Expect(events[0].key).To(Equal("obj-1"))
				Expect(events[1].key).To(Equal("obj-2"))
			})

			Describe("Kafka protocol responses", func() {
				var (
					broker  *sarama.MockBroker
					tenant  string
					topic   string
					ready   *sarama.MockMetadataResponse
					missing *sarama.MockMetadataResponse
				)

				// Configure failures at the Kafka boundary, using the same public configuration
				// as production. No publisher fields are replaced.
				configureBroker := func(metadata sarama.MockResponse, createErr, produceErr sarama.KError) {
					broker.SetHandlerByMap(map[string]sarama.MockResponse{
						"MetadataRequest": metadata,
						"CreateTopicsRequest": sarama.NewMockWrapper(&sarama.CreateTopicsResponse{
							Version:     3,
							TopicErrors: map[string]*sarama.TopicError{topic: {Err: createErr}},
						}),
						"ProduceRequest": sarama.NewMockProduceResponse(GinkgoT()).SetError(topic, 0, produceErr),
					})
				}

				topicChecks := func() int {
					count := 0
					for _, exchange := range broker.History() {
						request, ok := exchange.Request.(*sarama.MetadataRequest)
						if ok && !request.AllowAutoTopicCreation && len(request.Topics) == 1 && request.Topics[0] == topic {
							count++
						}
					}
					return count
				}

				createdTopics := func() []string {
					var topics []string
					for _, exchange := range broker.History() {
						if request, ok := exchange.Request.(*sarama.CreateTopicsRequest); ok {
							Expect(request.ValidateOnly).To(BeFalse())
							for name, detail := range request.TopicDetails {
								Expect(detail.NumPartitions).To(Equal(int32(1)))
								Expect(detail.ReplicationFactor).To(Equal(int16(-1)))
								Expect(detail.ConfigEntries).To(HaveLen(3))
								Expect(*detail.ConfigEntries["retention.ms"]).To(Equal("-1"))
								Expect(*detail.ConfigEntries["retention.bytes"]).To(Equal("-1"))
								Expect(*detail.ConfigEntries["cleanup.policy"]).To(Equal("delete"))
								topics = append(topics, name)
							}
						}
					}
					return topics
				}

				BeforeEach(func() {
					// Each test database starts from the migrated template, which may contain
					// outbox rows for seeded catalog roles. Publish those through the real test
					// broker before replacing it with the protocol mock below.
					drainPendingChanges()
					Expect(pub.Close()).To(Succeed())
					broker = sarama.NewMockBroker(GinkgoT(), 1)
					DeferCleanup(broker.Close)
					tenant = "protocol-" + uuid.New()
					topic = DefaultEventTopicPrefix + tenant
					ready = sarama.NewMockMetadataResponse(GinkgoT()).
						SetBroker(broker.Addr(), broker.BrokerID()).
						SetController(broker.BrokerID()).
						SetLeader(topic, 0, broker.BrokerID())
					missing = sarama.NewMockMetadataResponse(GinkgoT()).
						SetBroker(broker.Addr(), broker.BrokerID()).
						SetController(broker.BrokerID())
					configureBroker(ready, sarama.ErrNoError, sarama.ErrNoError)
					config := sarama.NewConfig()
					config.Version = sarama.V2_1_0_0
					config.ApiVersionsRequest = false
					config.Producer.Return.Successes = true
					config.Producer.Retry.Max = 0
					config.Metadata.RefreshFrequency = 0
					config.Metadata.Retry.Max = 0
					config.Admin.Retry.Max = 0
					config.Net.ReadTimeout = time.Second
					var err error
					registry = prometheus.NewRegistry()
					pub, err = NewEventPublisher().
						SetLogger(logger).
						SetDatabasePool(pool).
						SetKafkaConfig(config).
						SetKafkaBrokers(broker.Addr()).
						SetMetricsRegisterer(registry).
						SetListenWaitTimeout(50 * time.Millisecond).
						Build()
					Expect(err).ToNot(HaveOccurred())
					DeferCleanup(pub.Close)
				})

				It("Creates a missing topic once and skips checks after successful publication", func() {
					configureBroker(sarama.NewMockSequence(missing, ready), sarama.ErrNoError, sarama.ErrNoError)
					insertChange(tenant, "obj-1", "INSERT")
					cancel, done := startPublisher(pub)
					defer stopPublisher(cancel, done)
					Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
					insertChange(tenant, "obj-2", "UPDATE")
					Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
					Expect(createdTopics()).To(Equal([]string{topic}))
					Expect(topicChecks()).To(Equal(1))
					Expect(metricValue(registry, "event_publish_total")).To(Equal(float64(2)))
				})

				It("Does not try to create an existing topic", func() {
					insertChange(tenant, "obj-1", "INSERT")
					cancel, done := startPublisher(pub)
					defer stopPublisher(cancel, done)
					Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
					Expect(createdTopics()).To(BeEmpty())
					Expect(topicChecks()).To(Equal(1))
				})

				It("Tolerates another publisher creating the topic after the check", func() {
					configureBroker(sarama.NewMockSequence(missing, ready), sarama.ErrTopicAlreadyExists, sarama.ErrNoError)
					insertChange(tenant, "obj-1", "INSERT")
					cancel, done := startPublisher(pub)
					defer stopPublisher(cancel, done)
					Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
					Expect(createdTopics()).To(Equal([]string{topic}))
					Expect(metricValue(registry, "event_publish_total")).To(Equal(float64(1)))
				})

				It("Retains the event when the broker does not answer a metadata request", func() {
					configureBroker(nil, sarama.ErrNoError, sarama.ErrNoError)
					insertChange(tenant, "obj-1", "INSERT")
					cancel, done := startPublisher(pub)
					defer stopPublisher(cancel, done)
					Eventually(func() float64 {
						return metricValue(registry, "event_publish_errors_total")
					}).WithTimeout(5 * time.Second).Should(BeNumerically(">", 0))
					Expect(countChanges()).To(Equal(1))
					Expect(metricValue(registry, "event_publish_total")).To(BeZero())
				})

				DescribeTable(
					"Stops during topic preparation when the context is canceled",
					func(phase string) {
						handlers := map[string]sarama.MockResponse{}
						if phase == "creation" {
							handlers["MetadataRequest"] = missing
						}
						broker.SetHandlerByMap(handlers)
						insertChange(tenant, "obj-1", "INSERT")
						runCtx, cancel := context.WithCancel(drainCtx)
						done := make(chan struct{})
						var runErr error
						go func() {
							defer close(done)
							runErr = pub.Run(runCtx)
						}()
						defer func() {
							cancel()
							Eventually(done).WithTimeout(5 * time.Second).Should(BeClosed())
						}()

						// Wait until the admin request is in flight, with no broker response.
						if phase == "creation" {
							Eventually(createdTopics).WithTimeout(5 * time.Second).Should(ContainElement(topic))
						} else {
							Eventually(topicChecks).WithTimeout(5 * time.Second).Should(Equal(1))
						}
						cancel()
						// Shutdown must finish before the one-second Sarama read timeout.
						Eventually(done).WithTimeout(500 * time.Millisecond).Should(BeClosed())
						Expect(runErr).To(MatchError(context.Canceled))
						Expect(countChanges()).To(Equal(1))
						Expect(metricValue(registry, "event_publish_total")).To(BeZero())
						_, err := pool.Exec(drainCtx, "select id from changes for update nowait")
						Expect(err).ToNot(HaveOccurred())
					},
					Entry(
						"While describing a topic",
						"description",
					),
					Entry(
						"While creating a topic",
						"creation",
					),
				)

				DescribeTable(
					"Retains the event and retries after a Kafka failure",
					func(phase string) {
						switch phase {
						case "metadata timeout":
							configureBroker(missing.SetError(topic, sarama.ErrRequestTimedOut), sarama.ErrNoError, sarama.ErrNoError)
						case "metadata authorization":
							configureBroker(missing.SetError(topic, sarama.ErrTopicAuthorizationFailed), sarama.ErrNoError, sarama.ErrNoError)
						case "topic creation":
							configureBroker(missing, sarama.ErrTopicAuthorizationFailed, sarama.ErrNoError)
						case "publication":
							configureBroker(sarama.NewMockSequence(missing, ready), sarama.ErrNoError, sarama.ErrTopicAuthorizationFailed)
						}
						insertChange(tenant, "obj-1", "INSERT")
						cancel, done := startPublisher(pub)
						defer stopPublisher(cancel, done)
						Eventually(func() float64 {
							return metricValue(registry, "event_publish_errors_total")
						}).WithTimeout(5 * time.Second).Should(BeNumerically(">", 0))
						Expect(countChanges()).To(Equal(1))
						Expect(metricValue(registry, "event_publish_total")).To(BeZero())
						if phase == "topic creation" {
							configureBroker(sarama.NewMockSequence(missing, ready), sarama.ErrNoError, sarama.ErrNoError)
						} else {
							configureBroker(ready, sarama.ErrNoError, sarama.ErrNoError)
						}
						Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
						Expect(topicChecks()).To(BeNumerically(">=", 2))
						Expect(metricValue(registry, "event_publish_total")).To(Equal(float64(1)))
						switch phase {
						case "topic creation":
							Expect(createdTopics()).To(ContainElements(topic, topic))
						case "publication":
							Expect(createdTopics()).To(Equal([]string{topic}))
						}
					},
					Entry(
						"Broker-reported metadata timeout",
						"metadata timeout",
					),
					Entry(
						"Metadata authorization error",
						"metadata authorization",
					),
					Entry(
						"Topic creation error",
						"topic creation",
					),
					Entry(
						"Publish error",
						"publication",
					),
				)
			})
		})

		It("Publishes scoped actor references from outbox rows", func() {
			tenant := "actors-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			actorCases := []struct {
				json      string
				op        string
				eventType privatev1.EventType
			}{
				{
					json:      `{"user":{"id":"user-1","name":"alice","project":"team-a","tenant":"tenant-a"}}`,
					op:        "INSERT",
					eventType: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				},
				{
					json:      `{"user":{"id":"user-2","name":"alice","project":"","tenant":"system"}}`,
					op:        "UPDATE",
					eventType: privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
				},
				{
					json:      `{"service_account":{"id":"sa-1","name":"controller","project":"platform","tenant":"system"}}`,
					op:        "DELETE",
					eventType: privatev1.EventType_EVENT_TYPE_OBJECT_DELETED,
				},
				{
					json:      `{"service_account":{"id":"sa-2","name":"controller","project":"","tenant":"tenant-b"}}`,
					op:        "SIGNAL",
					eventType: privatev1.EventType_EVENT_TYPE_OBJECT_SIGNALED,
				},
			}
			changeIDs := make([]string, len(actorCases))
			for i, actorCase := range actorCases {
				changeIDs[i] = insertChangeWithActor(tenant, fmt.Sprintf("obj-%d", i+1), actorCase.op, actorCase.json)
			}

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			events := collectKafkaEvents(client, topic, len(actorCases))

			for i, consumed := range events {
				Expect(consumed.key).To(Equal(fmt.Sprintf("obj-%d", i+1)))
				Expect(consumed.event.GetId()).To(Equal(changeIDs[i]))
				Expect(consumed.event.GetType()).To(Equal(actorCases[i].eventType))
				Expect(consumed.event.GetProject().GetId()).To(Equal(fmt.Sprintf("obj-%d", i+1)))
				Expect(consumed.event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			}

			Expect(events[0].event.GetActor().GetUser().GetName()).To(Equal("alice"))
			Expect(events[0].event.GetActor().GetUser().GetProject()).To(Equal("team-a"))
			Expect(events[0].event.GetActor().GetUser().GetTenant()).To(Equal("tenant-a"))
			Expect(events[1].event.GetActor().GetUser().GetTenant()).To(Equal("system"))
			Expect(events[2].event.GetActor().GetServiceAccount().GetName()).To(Equal("controller"))
			Expect(events[2].event.GetActor().GetServiceAccount().GetProject()).To(Equal("platform"))
			Expect(events[2].event.GetActor().GetServiceAccount().GetTenant()).To(Equal("system"))
			Expect(events[3].event.GetActor().GetServiceAccount().GetName()).To(Equal("controller"))
			Expect(events[3].event.GetActor().GetServiceAccount().GetProject()).To(BeEmpty())
			Expect(events[3].event.GetActor().GetServiceAccount().GetTenant()).To(Equal("tenant-b"))
		})

		It("Publishes a NULL actor row before a later actor row", func() {
			tenant := "null-actor-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			firstID := insertChangeWithActor(tenant, "obj-1", "INSERT", nil)
			secondID := insertChangeWithActor(tenant, "obj-2", "INSERT", `{"user":{"name":"alice","project":"team-a","tenant":"tenant-a"}}`)

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			events := collectKafkaEvents(client, topic, 2)

			Expect(events[0].event.GetId()).To(Equal(firstID))
			Expect(events[0].event.GetActor()).To(BeNil())
			Expect(events[1].event.GetId()).To(Equal(secondID))
			Expect(events[1].event.GetActor().GetUser().GetName()).To(Equal("alice"))
		})

		It("Drops malformed actor JSON and continues draining later rows", func() {
			tenant := "bad-actor-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			const (
				rawActorFieldMarker = "raw-actor-field-marker"
				rawActorValueMarker = "raw-actor-value-marker"
				debugActorName      = "debug-actor-name-marker"
				debugActorProject   = "debug-actor-project-marker"
				debugActorTenant    = "debug-actor-tenant-marker"
			)
			var logs bytes.Buffer
			pub.logger = slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			insertChangeWithActor(tenant, "obj-bad", "INSERT", fmt.Sprintf(
				`{"user":{"name":"alice","project":"team-a","tenant":"tenant-a",%q:%q}}`,
				rawActorFieldMarker, rawActorValueMarker,
			))
			insertChangeWithActor(tenant, "obj-empty-actor", "INSERT", `{}`)
			validID := insertChangeWithActor(tenant, "obj-valid", "INSERT", fmt.Sprintf(
				`{"service_account":{"name":%q,"project":%q,"tenant":%q}}`,
				debugActorName, debugActorProject, debugActorTenant,
			))

			cancel, done := startPublisher(pub)
			publisherStopped := false
			stopPublisherOnce := func() {
				if publisherStopped {
					return
				}
				publisherStopped = true
				stopPublisher(cancel, done)
			}
			DeferCleanup(stopPublisherOnce)
			events := collectKafkaEvents(client, topic, 1)
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())

			Expect(events[0].event.GetId()).To(Equal(validID))
			Expect(events[0].event.GetActor().GetServiceAccount().GetName()).To(Equal(debugActorName))
			Expect(events[0].event.GetActor().GetServiceAccount().GetProject()).To(Equal(debugActorProject))
			Expect(events[0].event.GetActor().GetServiceAccount().GetTenant()).To(Equal(debugActorTenant))
			Expect(metricValue(registry, "event_publish_errors_total")).To(Equal(float64(2)))

			stopPublisherOnce()
			logOutput := logs.String()
			Expect(logOutput).To(ContainSubstring("invalid actor reference"))
			Expect(logOutput).ToNot(ContainSubstring(rawActorFieldMarker))
			Expect(logOutput).ToNot(ContainSubstring(rawActorValueMarker))
			Expect(logOutput).ToNot(ContainSubstring(debugActorName))
			Expect(logOutput).ToNot(ContainSubstring(debugActorProject))
			Expect(logOutput).ToNot(ContainSubstring(debugActorTenant))
		})

		It("Publishes actor references from DAO mutations and rolls back their outbox rows atomically", func() {
			tenant := "actor" + strings.ReplaceAll(uuid.New(), "-", "")
			topic := DefaultEventTopicPrefix + tenant
			userProjectID := "userproject" + strings.ReplaceAll(uuid.New(), "-", "")
			serviceAccountProjectID := "serviceproject" + strings.ReplaceAll(uuid.New(), "-", "")
			unattributedProjectID := "unattributedproject" + strings.ReplaceAll(uuid.New(), "-", "")
			rolledBackProjectID := "rollbackproject" + strings.ReplaceAll(uuid.New(), "-", "")
			actorUserLogin := "actor-" + strings.ReplaceAll(uuid.New(), "-", "")
			actorUserID := uuid.New()

			_, err := pool.Exec(drainCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{}')
			`, tenant)
			Expect(err).ToNot(HaveOccurred())
			_, err = pool.Exec(drainCtx, `
				insert into users (id, name, tenant, data)
				values ($1, $2, $3, jsonb_build_object('spec', jsonb_build_object('username', $4::text)))
			`, actorUserID, actorUserLogin, auth.SystemTenant, actorUserLogin)
			Expect(err).ToNot(HaveOccurred())
			// The fixture tenant and actor user are setup only; start with an empty outbox.
			_, err = pool.Exec(drainCtx, "truncate changes")
			Expect(err).ToNot(HaveOccurred())

			transactionManager, err := database.NewTxManager().
				SetLogger(logger).
				SetPool(pool).
				Build()
			Expect(err).ToNot(HaveOccurred())

			projectsDAO, err := dao.NewGenericDAO[*privatev1.Project]().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				AddLocalVariable("actor", eventActorFromContext).
				Build()
			Expect(err).ToNot(HaveOccurred())

			requestContext := func(ctx context.Context, name, method string) context.Context {
				ctx = auth.ContextWithSubject(ctx, &auth.Subject{User: name, Tenant: "system"})
				return auth.ContextWithAuthenticationMethod(ctx, method)
			}
			userActor := privatev1.EventActor_builder{
				User: privatev1.UserReference_builder{
					Id: actorUserID, Name: actorUserLogin, Tenant: auth.SystemTenant,
				}.Build(),
			}.Build()
			serviceAccountActor := privatev1.EventActor_builder{
				ServiceAccount: privatev1.ServiceAccountReference_builder{
					Name: "controller", Tenant: "system",
				}.Build(),
			}.Build()
			newProject := func(id, title string) *privatev1.Project {
				return privatev1.Project_builder{
					Id: id,
					Metadata: privatev1.Metadata_builder{
						Name: id, Tenant: tenant,
					}.Build(),
					Spec: privatev1.ProjectSpec_builder{Title: title}.Build(),
				}.Build()
			}

			rollbackTx, err := transactionManager.Begin(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			rollbackTxEnded := false
			DeferCleanup(func() {
				if rollbackTxEnded {
					return
				}
				rollbackErr := errors.New("rollback incomplete test transaction")
				rollbackTx.ReportError(&rollbackErr)
				Expect(rollbackTx.End(drainCtx)).To(Succeed())
			})
			rollbackMarker := errors.New("test rollback")
			rollbackTx.ReportError(&rollbackMarker)
			_, err = projectsDAO.Create().SetObject(newProject(rolledBackProjectID, "rolled back")).Do(
				requestContext(database.TxIntoContext(drainCtx, rollbackTx), actorUserLogin, "jwt"),
			)
			Expect(err).ToNot(HaveOccurred())
			err = rollbackTx.End(drainCtx)
			rollbackTxEnded = true
			Expect(err).To(Succeed())

			var objectExists bool
			err = pool.QueryRow(drainCtx,
				"select exists (select 1 from projects where id = $1)", rolledBackProjectID,
			).Scan(&objectExists)
			Expect(err).ToNot(HaveOccurred())
			Expect(objectExists).To(BeFalse())
			var rolledBackChanges int
			err = pool.QueryRow(drainCtx,
				"select count(*) from changes where data->>'id' = $1", rolledBackProjectID,
			).Scan(&rolledBackChanges)
			Expect(err).ToNot(HaveOccurred())
			Expect(rolledBackChanges).To(BeZero())

			tx, err := transactionManager.Begin(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			txEnded := false
			DeferCleanup(func() {
				if txEnded {
					return
				}
				rollbackErr := errors.New("incomplete DAO actor test transaction")
				tx.ReportError(&rollbackErr)
				Expect(tx.End(drainCtx)).To(Succeed())
			})
			txCtx := database.TxIntoContext(drainCtx, tx)
			userCtx := requestContext(txCtx, actorUserLogin, "jwt")
			serviceAccountCtx := requestContext(txCtx, "controller", "serviceaccount")

			createdUserProject, err := projectsDAO.Create().
				SetObject(newProject(userProjectID, "user project")).Do(userCtx)
			Expect(err).ToNot(HaveOccurred())
			createdServiceAccountProject, err := projectsDAO.Create().
				SetObject(newProject(serviceAccountProjectID, "service account project")).Do(serviceAccountCtx)
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDAO.Create().
				SetObject(newProject(unattributedProjectID, "unattributed project")).Do(txCtx)
			Expect(err).ToNot(HaveOccurred())

			updatedUserProject := proto.Clone(createdUserProject.GetObject()).(*privatev1.Project)
			updatedUserProject.GetSpec().SetTitle("updated by user")
			_, err = projectsDAO.Update().SetObject(updatedUserProject).Do(userCtx)
			Expect(err).ToNot(HaveOccurred())
			updatedServiceAccountProject := proto.Clone(createdServiceAccountProject.GetObject()).(*privatev1.Project)
			updatedServiceAccountProject.GetSpec().SetTitle("updated by service account")
			_, err = projectsDAO.Update().SetObject(updatedServiceAccountProject).Do(serviceAccountCtx)
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDAO.Signal().SetId(userProjectID).Do(userCtx)
			Expect(err).ToNot(HaveOccurred())
			_, err = projectsDAO.Delete().SetId(userProjectID).Do(userCtx)
			Expect(err).ToNot(HaveOccurred())

			err = tx.End(drainCtx)
			txEnded = true
			Expect(err).To(Succeed())
			Expect(countChanges()).To(Equal(8))
			var unattributedActor []byte
			err = pool.QueryRow(drainCtx,
				"select actor from changes where data->>'id' = $1", unattributedProjectID,
			).Scan(&unattributedActor)
			Expect(err).ToNot(HaveOccurred())
			Expect(unattributedActor).To(BeNil())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			events := collectKafkaEvents(client, topic, 8)
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())

			eventsByProject := make(map[string][]*privatev1.Event)
			for _, consumed := range events {
				Expect(consumed.topic).To(Equal(topic))
				Expect(consumed.key).To(Equal(consumed.event.GetProject().GetId()))
				Expect(consumed.event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
				eventsByProject[consumed.event.GetProject().GetId()] = append(
					eventsByProject[consumed.event.GetProject().GetId()], consumed.event,
				)
			}
			Expect(eventsByProject[userProjectID]).To(HaveLen(5))
			Expect(eventsByProject[serviceAccountProjectID]).To(HaveLen(2))
			Expect(eventsByProject[unattributedProjectID]).To(HaveLen(1))
			Expect(eventsByProject[unattributedProjectID][0].GetActor()).To(BeNil())
			var userEventTypes, serviceAccountEventTypes []privatev1.EventType
			for _, event := range eventsByProject[userProjectID] {
				Expect(proto.Equal(event.GetActor(), userActor)).To(BeTrue())
				userEventTypes = append(userEventTypes, event.GetType())
			}
			for _, event := range eventsByProject[serviceAccountProjectID] {
				Expect(proto.Equal(event.GetActor(), serviceAccountActor)).To(BeTrue())
				serviceAccountEventTypes = append(serviceAccountEventTypes, event.GetType())
			}
			Expect(userEventTypes).To(ConsistOf(
				privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
				privatev1.EventType_EVENT_TYPE_OBJECT_SIGNALED,
				privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
				privatev1.EventType_EVENT_TYPE_OBJECT_DELETED,
			))
			Expect(serviceAccountEventTypes).To(ConsistOf(
				privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
			))
		})
		insertTenant := func(id string) {
			_, err := pool.Exec(drainCtx, `
				insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{}')
			`, id)
			Expect(err).ToNot(HaveOccurred())
		}

		insertProject := func(id, tenant, title string) {
			_, err := pool.Exec(drainCtx, `
				insert into projects (id, tenant, project, name, creator, data)
				values ($1, $2, '', $3, 'system', $4)
			`, id, tenant, id, fmt.Sprintf(`{"spec":{"title":%q}}`, title))
			Expect(err).ToNot(HaveOccurred())
		}

		It("Refreshes the unpublished event count while running", func() {
			drainPendingChanges()
			tenant := "metrics-" + uuid.New()
			insertChange(tenant, "p-1", "INSERT")
			insertChange(tenant, "p-2", "INSERT")
			Expect(pub.Close()).To(Succeed())
			registry = prometheus.NewRegistry()
			release := make(chan struct{})
			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(registry).
				SetMetricsInterval(20 * time.Millisecond).
				SetPublishCallback(func(ctx context.Context, _ *privatev1.Event) error {
					select {
					case <-release:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			Expect(metricValue(registry, "event_unpublished_count")).To(BeZero())
			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			Eventually(func() float64 {
				return metricValue(registry, "event_unpublished_count")
			}).WithTimeout(5 * time.Second).Should(Equal(float64(2)))
			close(release)
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(BeZero())
			Eventually(func() float64 {
				return metricValue(registry, "event_unpublished_count")
			}).WithTimeout(5 * time.Second).Should(BeZero())
		})

		It("Does not claim a row from an open transaction ahead of a committed higher ID", func() {
			drainPendingChanges()
			tenant := "xmin-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			tx, err := pool.Begin(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			defer func() {
				_ = tx.Rollback(drainCtx)
			}()

			_, err = tx.Exec(drainCtx, `
				insert into changes ("table", op, data)
				values (
					'projects',
					'INSERT',
					jsonb_build_object(
						'id', 'obj-open',
						'tenant', $1::text
					)
				)
			`, tenant)
			Expect(err).ToNot(HaveOccurred())

			insertChange(tenant, "obj-committed", "INSERT")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, topic)
			}).WithTimeout(time.Second).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Expect(countChanges()).To(Equal(1))

			var hiddenCount int
			err = tx.QueryRow(drainCtx, "select count(*) from changes").Scan(&hiddenCount)
			Expect(err).ToNot(HaveOccurred())
			Expect(hiddenCount).To(Equal(2))

			err = tx.Commit(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			notifyChanges(drainCtx, pool)

			events := collectKafkaEvents(client, topic, 2)
			Expect(events[0].key).To(Equal("obj-open"))
			Expect(events[1].key).To(Equal("obj-committed"))
			Expect(events[0].headers).To(BeEmpty())
			Expect(events[1].headers).To(BeEmpty())
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(events[1].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(countChanges()).To(Equal(0))
		})

		It("Re-publishes the same row when the process crashes before delete", func() {
			drainPendingChanges()
			tenant := "crash-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			changeID := insertChangeWithActor(tenant, "obj-1", "INSERT", `{"user":{"name":"alice","project":"team-a","tenant":"tenant-a"}}`)
			Expect(pub.Close()).To(Succeed())

			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetPublishCallback(func(context.Context, *privatev1.Event) error {
					return errors.New("simulated crash")
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			cancel, done := startPublisher(pub)
			_ = collectKafkaEvents(client, topic, 1)
			Expect(countChanges()).To(Equal(1))
			stopPublisher(cancel, done)

			Expect(pub.Close()).To(Succeed())
			registry = prometheus.NewRegistry()
			pub, err = newTestEventPublisher(pool, registry)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			cancel, done = startPublisher(pub)
			defer stopPublisher(cancel, done)

			events := collectKafkaEvents(client, topic, 2)
			Expect(events[0].key).To(Equal("obj-1"))
			Expect(events[1].key).To(Equal("obj-1"))
			Expect(events[0].headers).To(BeEmpty())
			Expect(events[1].headers).To(BeEmpty())
			Expect(events[0].event.GetId()).To(Equal(changeID))
			Expect(events[1].event.GetId()).To(Equal(changeID))
			Expect(events[0].event.GetActor().GetUser().GetName()).To(Equal("alice"))
			Expect(events[1].event.GetActor().GetUser().GetName()).To(Equal("alice"))
			Expect(countChanges()).To(Equal(0))
		})

		It("Rolls back the transaction when processing is canceled", func() {
			drainPendingChanges()
			tenant := "cancel-" + uuid.New()
			insertChange(tenant, "obj-1", "INSERT")
			Expect(pub.Close()).To(Succeed())
			runCtx, cancel := context.WithCancel(drainCtx)
			defer cancel()
			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetPublishCallback(func(ctx context.Context, _ *privatev1.Event) error {
					cancel()
					return ctx.Err()
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			done := make(chan error, 1)
			go func() { done <- pub.Run(runCtx) }()
			Eventually(done).WithTimeout(5 * time.Second).Should(Receive(MatchError(context.Canceled)))
			Expect(countChanges()).To(Equal(1))
			// Another transaction must be able to lock the retained row immediately.
			_, err = pool.Exec(drainCtx, "select id from changes for update nowait")
			Expect(err).ToNot(HaveOccurred())
		})

		It("Skips a row that cannot be encoded and continues draining later rows", func() {
			badTenant := "badop-" + uuid.New()
			badTopic := DefaultEventTopicPrefix + badTenant
			tenant := "keep-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			admin, err := sarama.NewClusterAdmin([]string{kafkaBroker.Brokers()}, client.Config())
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(admin.Close)
			Expect(admin.CreateTopic(topic, &sarama.TopicDetail{
				NumPartitions:     1,
				ReplicationFactor: 1,
			}, false)).To(Succeed())
			Eventually(func() error {
				if err := client.RefreshMetadata(topic); err != nil {
					return err
				}
				_, err := client.Partitions(topic)
				return err
			}).WithTimeout(5 * time.Second).WithPolling(50 * time.Millisecond).Should(Succeed())
			insertChange(badTenant, "obj-1", "TRUNCATE")
			insertChange(tenant, "obj-1", "INSERT")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, badTopic)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))
			Expect(metricValue(registry, "event_publish_errors_total")).To(Equal(float64(1)))

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("obj-1"))
			Expect(events[0].event.GetProject().GetId()).To(Equal("obj-1"))
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
		})

		It("Skips a row that cannot be routed and continues draining later rows", func() {
			badTenant := "emptyid-" + uuid.New()
			badTopic := DefaultEventTopicPrefix + badTenant
			tenant := "keep-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			insertChange(badTenant, "", "INSERT")
			insertChange(tenant, "obj-1", "INSERT")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, badTopic)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))
			Expect(metricValue(registry, "event_publish_errors_total")).To(Equal(float64(1)))

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("obj-1"))
			Expect(events[0].event.GetProject().GetId()).To(Equal("obj-1"))
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
		})

		It("Skips non-Event payloads and continues draining later rows", func() {
			drainPendingChanges()
			skipTenant := "skip-" + uuid.New()
			skipTopic := DefaultEventTopicPrefix + skipTenant
			tenant := "keep-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			_, err := pool.Exec(drainCtx, `
				insert into changes ("table", op, data)
				values (
					'objects',
					'INSERT',
					jsonb_build_object(
						'id', 'obj-1',
						'tenant', $1::text
					)
				)
			`, skipTenant)
			Expect(err).ToNot(HaveOccurred())
			insertChange(tenant, "obj-1", "INSERT")
			Expect(countChanges()).To(Equal(2))

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Consistently(func() bool {
				return kafkaHasTopic(client, skipTopic)
			}).WithTimeout(300 * time.Millisecond).WithPolling(50 * time.Millisecond).Should(BeFalse())
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("obj-1"))
			Expect(events[0].headers).To(BeEmpty())
			Expect(events[0].event.GetProject().GetId()).To(Equal("obj-1"))
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
		})

		It("Drains all batches without waiting for another notification", func() {
			tenant := "batch-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			Expect(pub.Close()).To(Succeed())

			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetBatchSize(2).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			insertChange(tenant, "obj-1", "INSERT")
			insertChange(tenant, "obj-2", "INSERT")
			insertChange(tenant, "obj-3", "INSERT")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)

			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))

			events := collectKafkaEvents(client, topic, 3)
			Expect(events[0].key).To(Equal("obj-1"))
			Expect(events[1].key).To(Equal("obj-2"))
			Expect(events[2].key).To(Equal("obj-3"))
		})

		It("Publishes to the configured topic prefix", func() {
			tenant := "prefix-" + uuid.New()
			prefix := "custom.events."
			topic := prefix + tenant
			Expect(pub.Close()).To(Succeed())

			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetKafkaTopicPrefix(prefix).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			insertChange(tenant, "obj-1", "INSERT")
			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].topic).To(Equal(topic))
			Expect(events[0].key).To(Equal("obj-1"))
		})

		It("Publishes trigger-written insert, signal, update, and delete events", func() {
			tenant := "acme-" + uuid.New()
			objectID := "p-1"
			topic := DefaultEventTopicPrefix + tenant

			insertTenant(tenant)
			insertProject(objectID, tenant, "Acme")

			tx, err := pool.Begin(drainCtx)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(drainCtx, `set local osac.signal = 'on'`)
			Expect(err).ToNot(HaveOccurred())
			_, err = tx.Exec(drainCtx, `
				update projects
				set version = version
				where id = $1
			`, objectID)
			Expect(err).ToNot(HaveOccurred())
			Expect(tx.Commit(drainCtx)).To(Succeed())

			_, err = pool.Exec(drainCtx, `
				update projects
				set data = '{"spec":{"title":"Updated"}}'
				where id = $1
			`, objectID)
			Expect(err).ToNot(HaveOccurred())

			_, err = pool.Exec(drainCtx, `
				delete from projects
				where id = $1
			`, objectID)
			Expect(err).ToNot(HaveOccurred())

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			Eventually(countChanges).WithTimeout(5 * time.Second).Should(Equal(0))

			// Inserting a tenant also creates the empty default project, and that trigger runs
			// before enqueue_change on tenants, so the default project is published first.
			events := collectKafkaEvents(client, topic, 6)
			Expect(events[0].topic).To(Equal(topic))
			Expect(events[0].headers).To(BeEmpty())
			Expect(events[0].event.GetId()).ToNot(BeEmpty())
			Expect(events[0].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[0].event.GetProject()).ToNot(BeNil())
			Expect(events[0].event.GetProject().GetId()).ToNot(Equal(objectID))
			Expect(events[0].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))

			Expect(events[1].key).To(Equal(tenant))
			Expect(events[1].headers).To(BeEmpty())
			Expect(events[1].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[1].event.GetTenant().GetId()).To(Equal(tenant))

			Expect(events[2].key).To(Equal(objectID))
			Expect(events[2].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[2].event.GetProject().GetId()).To(Equal(objectID))
			Expect(events[2].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(events[2].event.GetProject().GetSpec().GetTitle()).To(Equal("Acme"))

			Expect(events[3].key).To(Equal(objectID))
			Expect(events[3].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_SIGNALED))
			Expect(events[3].event.GetProject().GetMetadata().GetVersion()).To(Equal(int32(0)))
			Expect(events[3].event.GetProject().GetSpec().GetTitle()).To(Equal("Acme"))

			Expect(events[4].key).To(Equal(objectID))
			Expect(events[4].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED))
			Expect(events[4].event.GetProject().GetSpec().GetTitle()).To(Equal("Updated"))

			Expect(events[5].key).To(Equal(objectID))
			Expect(events[5].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_DELETED))
			Expect(events[5].event.GetProject().GetSpec().GetTitle()).To(Equal("Updated"))
		})

		Describe("Generic server mutations", func() {
			var (
				projects   *GenericServer[*privatev1.Project]
				manager    database.TxManager
				tenant     string
				operatorID string
			)

			insertUser := func(userTenant, name, login string) string {
				id := uuid.New()
				_, err := pool.Exec(drainCtx, `
					insert into users (id, name, tenant, data)
					values ($1, $2, $3, jsonb_build_object('spec', jsonb_build_object('username', $4::text)))
				`, id, name, userTenant, login)
				Expect(err).NotTo(HaveOccurred())
				return id
			}

			BeforeEach(func() {
				// Seed the resource tenant and discard the unrelated bootstrap events.
				tenant = "actor-test-" + uuid.New()
				insertTenant(tenant)
				insertTenant("home-tenant")
				operatorID = insertUser(auth.SystemTenant, "operator", "operator")
				_, err := pool.Exec(drainCtx, "truncate changes")
				Expect(err).NotTo(HaveOccurred())

				// Use the normal generic server builder and a transaction manager for this database.
				manager, err = database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
				Expect(err).NotTo(HaveOccurred())
				projects, err = NewGenericServer[*privatev1.Project]().
					SetLogger(logger).
					SetService(privatev1.Projects_ServiceDesc.ServiceName).
					SetAttributionLogic(attribution).
					SetTenancyLogic(tenancy).
					Build()
				Expect(err).NotTo(HaveOccurred())
			})

			createProject := func(ctx context.Context, name string) (object *privatev1.Project, err error) {
				request := privatev1.ProjectsCreateRequest_builder{
					Object: privatev1.Project_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   name,
							Tenant: tenant,
						}.Build(),
						Spec: privatev1.ProjectSpec_builder{
							Title: "Created project",
						}.Build(),
					}.Build(),
				}.Build()
				var response *privatev1.ProjectsCreateResponse
				err = projects.Create(ctx, request, &response)
				object = response.GetObject()
				return
			}

			DescribeTable("Persists the scoped actor on every change and preserves the Kafka event",
				func(method, homeTenant, accountName, variant, name string) {
					expectedActor := fmt.Sprintf(`{%q:{"name":%q,"tenant":%q}}`, variant, name, homeTenant)
					if variant == "user" {
						userID := insertUser(homeTenant, name, "principal")
						expectedActor = fmt.Sprintf(`{"user":{"id":%q,"name":%q,"tenant":%q}}`, userID, name, homeTenant)
					}
					expectedEventActor := &privatev1.EventActor{}
					Expect(protojson.Unmarshal([]byte(expectedActor), expectedEventActor)).To(Succeed())

					// Use a principal whose home tenant differs from the object's tenant.
					caller := auth.ContextWithSubject(drainCtx, &auth.Subject{
						User:               "principal",
						Tenant:             homeTenant,
						Tenants:            auth.AllTenants,
						ServiceAccountName: accountName,
					})
					caller = auth.ContextWithAuthenticationMethod(caller, method)

					// Commit each mutation independently so none can reuse a previous actor setting.
					var project *privatev1.Project
					Expect(manager.Run(caller, func(ctx context.Context) (err error) {
						project, err = createProject(ctx, "actor-test")
						return
					})).To(Succeed())
					id := project.GetId()
					Expect(manager.Run(caller, func(ctx context.Context) error {
						var response *privatev1.ProjectsUpdateResponse
						return projects.Update(ctx, privatev1.ProjectsUpdateRequest_builder{
							Object: privatev1.Project_builder{
								Id: id,
								Spec: privatev1.ProjectSpec_builder{
									Title: "Updated project",
								}.Build(),
							}.Build(),
							UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
						}.Build(), &response)
					})).To(Succeed())
					Expect(manager.Run(caller, func(ctx context.Context) error {
						var response *privatev1.ProjectsSignalResponse
						return projects.Signal(ctx, privatev1.ProjectsSignalRequest_builder{Id: id}.Build(), &response)
					})).To(Succeed())
					Expect(manager.Run(caller, func(ctx context.Context) error {
						var response *privatev1.ProjectsDeleteResponse
						return projects.Delete(ctx, privatev1.ProjectsDeleteRequest_builder{Id: id}.Build(), &response)
					})).To(Succeed())

					// Delete marks the object as deleting (UPDATE), then archives and removes it (DELETE).
					var archived bool
					Expect(pool.QueryRow(drainCtx, "select exists(select from archived_projects where id = $1)", id).
						Scan(&archived)).To(Succeed())
					Expect(archived).To(BeTrue())
					expected := []struct {
						op        string
						eventType privatev1.EventType
						title     string
					}{
						{"INSERT", privatev1.EventType_EVENT_TYPE_OBJECT_CREATED, "Created project"},
						{"UPDATE", privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED, "Updated project"},
						{"SIGNAL", privatev1.EventType_EVENT_TYPE_OBJECT_SIGNALED, "Updated project"},
						{"UPDATE", privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED, "Updated project"},
						{"DELETE", privatev1.EventType_EVENT_TYPE_OBJECT_DELETED, "Updated project"},
					}
					var changeIDs []string
					rows, err := pool.Query(drainCtx, `
						select id, op, actor from changes where "table" = 'projects' and data->>'id' = $1 order by id
					`, id)
					Expect(err).NotTo(HaveOccurred())
					defer rows.Close()
					for rows.Next() {
						var changeID, op string
						var actor []byte
						Expect(rows.Scan(&changeID, &op, &actor)).To(Succeed())
						Expect(len(changeIDs)).To(BeNumerically("<", len(expected)))
						Expect(op).To(Equal(expected[len(changeIDs)].op))
						Expect(actor).To(MatchJSON(expectedActor))
						changeIDs = append(changeIDs, changeID)
					}
					Expect(rows.Err()).NotTo(HaveOccurred())
					Expect(changeIDs).To(HaveLen(len(expected)))

					// Check publication against those same outbox rows, including the scoped actor.
					drainPendingChanges()
					events := collectKafkaEvents(client, DefaultEventTopicPrefix+tenant, len(changeIDs))
					for i, item := range events {
						Expect(item.event.GetId()).To(Equal(changeIDs[i]))
						Expect(proto.Equal(item.event.GetActor(), expectedEventActor)).To(BeTrue())
						Expect(item.event.GetType()).To(Equal(expected[i].eventType))
						Expect(item.key).To(Equal(id))
						payload := item.event.GetProject()
						Expect(payload.GetId()).To(Equal(id))
						Expect(payload.GetMetadata().GetTenant()).To(Equal(tenant))
						Expect(payload.GetMetadata().GetCreator()).To(Equal("system"))
						Expect(payload.GetSpec().GetTitle()).To(Equal(expected[i].title))
					}
				},
				Entry("Tenant user", "jwt", "home-tenant", "", "user", "principal"),
				Entry("Tenant service account", "serviceaccount", "home-tenant", "", "service_account", "principal"),
				Entry("System user", "jwt", "system", "", "user", "principal"),
				Entry("System JWT service account",
					"jwt", "system", "system-controller", "service_account", "system-controller"),
			)

			It("Keeps the home tenant of a platform-scoped user", func() {
				// Platform scope replaces the subject's tenant with the system tenant, so the actor
				// uses the preserved home tenant to stay attributed to the user's own tenant.
				userID := insertUser(tenant, "principal", "principal")
				insertUser(auth.SystemTenant, "other-principal", "principal")
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{
					User:           "principal",
					Tenant:         auth.SystemTenant,
					PlatformScoped: true,
					HomeTenant:     tenant,
				})
				caller = auth.ContextWithAuthenticationMethod(caller, "jwt")
				var project *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err = createProject(ctx, "platform-scoped")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(fmt.Sprintf(`{"user":{"id":%q,"name":"principal","tenant":%q}}`, userID, tenant)))
			})

			It("Keeps the namespace of an emergency Kubernetes service account", func() {
				// Emergency accounts get platform scope, but their actor keeps the account's
				// namespace as the home tenant.
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{
					User:           "emergency",
					Tenant:         auth.SystemTenant,
					PlatformScoped: true,
					HomeTenant:     "osac",
				})
				caller = auth.ContextWithAuthenticationMethod(caller, "serviceaccount")
				var project *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err = createProject(ctx, "emergency-actor")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(`{"service_account":{"name":"emergency","tenant":"osac"}}`))
			})

			It("Binds a managed service-account actor to the account ID", func() {
				// A Kubernetes account or a recreated managed account can share the name and tenant,
				// so the actor carries the managed account's resource ID as well.
				accountID := uuid.New()
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{
					User:                  "osac-sa-" + tenant + "-" + accountID,
					Tenant:                tenant,
					ManagedServiceAccount: true,
					ServiceAccountName:    "robot",
					ServiceAccountID:      accountID,
				})
				caller = auth.ContextWithAuthenticationMethod(caller, "jwt")
				var project *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err = createProject(ctx, "managed-actor")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(fmt.Sprintf(
					`{"service_account":{"id":%q,"name":"robot","tenant":%q}}`, accountID, tenant)))
			})

			It("Resolves the stored user behind the login name", func() {
				// The stored resource name need not be derived from the login.
				userID := insertUser(tenant, "custom-user", "John.Doe")

				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{User: "John.Doe", Tenant: tenant})
				caller = auth.ContextWithAuthenticationMethod(caller, "jwt")
				var project *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err = createProject(ctx, "resolved-user")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(fmt.Sprintf(
					`{"user":{"id":%q,"name":"custom-user","tenant":%q}}`, userID, tenant)))
			})

			It("Attributes a Keycloak service account even when a User has the same login", func() {
				const login = "service-account-automation"
				insertUser(tenant, "old-provisioned-user", login)
				caller := jwtSubjectContext(drainCtx, &auth.Subject{
					User:               login,
					Tenant:             tenant,
					ServiceAccountName: login,
				})
				var project *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err = createProject(ctx, "jwt-service-account")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(fmt.Sprintf(
					`{"service_account":{"name":%q,"tenant":%q}}`, login, tenant)))
			})

			DescribeTable("Leaves unresolved users unattributed",
				func(duplicate bool) {
					insertUser(auth.SystemTenant, "system-principal", "principal")
					if duplicate {
						insertUser(tenant, "first-principal", "principal")
						insertUser(tenant, "second-principal", "principal")
					}
					caller := jwtSubjectContext(drainCtx, &auth.Subject{
						User:           "principal",
						Tenant:         auth.SystemTenant,
						PlatformScoped: true,
						HomeTenant:     tenant,
					})
					var project *privatev1.Project
					Expect(manager.Run(caller, func(ctx context.Context) (err error) {
						project, err = createProject(ctx, "unresolved-user")
						return
					})).To(Succeed())
					var actor []byte
					Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
						Scan(&actor)).To(Succeed())
					Expect(actor).To(BeNil())
				},
				Entry("With a matching login only in another tenant", false),
				Entry("With duplicate logins in the home tenant", true),
			)

			DescribeTable("Distinguishes an unknown home tenant from a system home tenant",
				func(homeTenant string) {
					// Both subjects have system authorization scope and the same login as a live system User.
					caller := jwtSubjectContext(drainCtx, &auth.Subject{
						User:           "operator",
						Tenant:         auth.SystemTenant,
						PlatformScoped: true,
						HomeTenant:     homeTenant,
					})
					var project *privatev1.Project
					Expect(manager.Run(caller, func(ctx context.Context) (err error) {
						project, err = createProject(ctx, "system-scoped")
						return
					})).To(Succeed())
					var actor []byte
					Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", project.GetId()).
						Scan(&actor)).To(Succeed())
					if homeTenant == "" {
						Expect(actor).To(BeNil())
					} else {
						Expect(actor).To(MatchJSON(fmt.Sprintf(
							`{"user":{"id":%q,"name":"operator","tenant":"system"}}`, operatorID)))
					}
				},
				Entry("With an unknown home tenant", ""),
				Entry("With a genuine system home tenant", auth.SystemTenant),
			)

			It("Rolls a generic mutation and its actor-bearing change back together", func() {
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{User: "operator", Tenant: auth.SystemTenant})
				caller = auth.ContextWithAuthenticationMethod(caller, "jwt")
				rollback := errors.New("request failed after creating project")
				var id string
				Expect(manager.Run(caller, func(ctx context.Context) error {
					project, err := createProject(ctx, "rollback")
					Expect(err).NotTo(HaveOccurred())
					id = project.GetId()
					tx, err := database.TxFromContext(ctx)
					Expect(err).NotTo(HaveOccurred())
					var actor []byte
					Expect(tx.QueryRow(ctx, "select actor from changes where data->>'id' = $1", id).Scan(&actor)).
						To(Succeed())
					Expect(actor).To(MatchJSON(fmt.Sprintf(`{"user":{"id":%q,"name":"operator","tenant":"system"}}`, operatorID)))
					return rollback
				})).To(MatchError(rollback))
				var exists bool
				Expect(pool.QueryRow(drainCtx, "select exists(select from projects where id = $1)", id).
					Scan(&exists)).To(Succeed())
				Expect(exists).To(BeFalse())
				Expect(countChanges()).To(BeZero())
			})

			It("Clears the actor for a guest write in the same transaction", func() {
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{User: "operator", Tenant: auth.SystemTenant})
				caller = auth.ContextWithAuthenticationMethod(caller, "jwt")
				var guestProject *privatev1.Project
				Expect(manager.Run(caller, func(ctx context.Context) (err error) {
					project, err := createProject(ctx, "authenticated")
					Expect(err).NotTo(HaveOccurred())
					tx, err := database.TxFromContext(ctx)
					Expect(err).NotTo(HaveOccurred())
					var actor []byte
					Expect(tx.QueryRow(ctx, "select actor from changes where data->>'id' = $1", project.GetId()).
						Scan(&actor)).To(Succeed())
					Expect(actor).NotTo(BeNil())
					guestProject, err = createProject(auth.ContextWithSubject(ctx, auth.Guest), "guest")
					return
				})).To(Succeed())
				var actor []byte
				Expect(pool.QueryRow(drainCtx, "select actor from changes where data->>'id' = $1", guestProject.GetId()).
					Scan(&actor)).To(Succeed())
				Expect(actor).To(BeNil())
			})

			It("Rejects a named subject without a recognized authentication method", func() {
				caller := auth.ContextWithSubject(drainCtx, &auth.Subject{User: "operator"})
				Expect(manager.Run(caller, func(ctx context.Context) error {
					_, err := createProject(ctx, "unclassified")
					return err
				})).NotTo(Succeed())
				Expect(countChanges()).To(BeZero())
				Expect(manager.Run(auth.ContextWithAuthenticationMethod(caller, "jwt"), func(ctx context.Context) error {
					_, err := createProject(ctx, "unclassified")
					return err
				})).To(Succeed())
			})
		})

		It("Publishes object changes through the listener loop", func() {
			tenant := "acme-" + uuid.New()
			objectID := "p-2"
			topic := DefaultEventTopicPrefix + tenant
			runCtx, cancel := context.WithCancel(drainCtx)
			defer cancel()

			done := make(chan error, 1)
			go func() {
				done <- pub.Run(runCtx)
			}()

			insertTenant(tenant)
			insertProject(objectID, tenant, "Listened")

			events := collectKafkaEvents(client, topic, 3)
			Expect(events[1].key).To(Equal(tenant))
			Expect(events[1].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[1].event.GetTenant().GetId()).To(Equal(tenant))
			Expect(events[2].key).To(Equal(objectID))
			Expect(events[2].event.GetType()).To(Equal(privatev1.EventType_EVENT_TYPE_OBJECT_CREATED))
			Expect(events[2].event.GetProject().GetId()).To(Equal(objectID))
			Expect(events[2].event.GetProject().GetMetadata().GetTenant()).To(Equal(tenant))
			Expect(events[2].event.GetProject().GetSpec().GetTitle()).To(Equal("Listened"))

			cancel()
			Eventually(done).Should(Receive(MatchError(context.Canceled)))
		})

		It("Normalizes custom table and channel names and publishes changes", func() {
			drainPendingChanges()
			table := "custom_changes"
			channel := "custom_changes_channel"
			Expect(pub.Close()).To(Succeed())

			var err error
			pub, err = NewEventPublisher().
				SetLogger(logger).
				SetDatabasePool(pool).
				SetKafkaConfig(kafkaConfig).
				SetKafkaBrokers(kafkaBroker.Brokers()).
				SetMetricsRegisterer(prometheus.NewRegistry()).
				SetTable(strings.ToUpper(table)).
				SetChannel(strings.ToUpper(channel)).
				Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pub.Close)

			tenant := "custom-" + uuid.New()
			topic := DefaultEventTopicPrefix + tenant
			insertChange(tenant, "from-default", "INSERT")

			cancel, done := startPublisher(pub)
			defer stopPublisher(cancel, done)
			Consistently(done, "50ms").ShouldNot(Receive())

			_, err = pool.Exec(drainCtx, `
				create table custom_changes (
					id uuid primary key default uuidv7(),
					"table" text not null,
					op text not null,
					data jsonb not null,
					actor jsonb,
					"timestamp" timestamptz not null default now()
				)
			`)
			Expect(err).ToNot(HaveOccurred())
			_, err = pool.Exec(drainCtx, `
				insert into custom_changes ("table", op, data)
				values (
					'projects',
					'INSERT',
					jsonb_build_object(
						'id', $2::text,
						'tenant', $1::text
					)
				)
			`, tenant, "from-custom")
			Expect(err).ToNot(HaveOccurred())
			_, err = pool.Exec(drainCtx, "select pg_notify($1, 'test')", channel)
			Expect(err).ToNot(HaveOccurred())

			events := collectKafkaEvents(client, topic, 1)
			Expect(events[0].key).To(Equal("from-custom"))

			var customCount int
			err = pool.QueryRow(drainCtx, "select count(*) from custom_changes").Scan(&customCount)
			Expect(err).ToNot(HaveOccurred())
			Expect(customCount).To(Equal(0))
			Expect(countChanges()).To(Equal(1))
		})
	})
})
