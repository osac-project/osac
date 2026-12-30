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
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/IBM/sarama"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// eventsCollector reads events from a Watch stream in the background and collects them for later assertions.
type eventsCollector struct {
	lock   sync.Mutex
	events []*publicv1.Event
	err    error
}

// Collect reads events from the stream in a goroutine until the stream ends or the context is canceled.
func (c *eventsCollector) Collect(stream publicv1.Events_WatchClient) {
	go func() {
		defer GinkgoRecover()
		for {
			response, err := stream.Recv()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					c.lock.Lock()
					c.err = err
					c.lock.Unlock()
				}
				return
			}
			c.lock.Lock()
			c.events = append(c.events, response.GetEvent())
			c.lock.Unlock()
		}
	}()
}

// Events returns a snapshot of collected events, safe for use with Eventually/Consistently.
func (c *eventsCollector) Events() []*publicv1.Event {
	c.lock.Lock()
	defer c.lock.Unlock()
	result := make([]*publicv1.Event, len(c.events))
	copy(result, c.events)
	return result
}

func (c *eventsCollector) Err() error {
	c.lock.Lock()
	defer c.lock.Unlock()
	return c.err
}

var _ = Describe("Events server visibility", Ordered, func() {
	var (
		broker      *kafka.Container
		kafkaClient sarama.Client
		kafkaConfig *sarama.Config
		producer    sarama.SyncProducer
	)

	BeforeAll(func() {
		var err error
		broker, err = kafka.NewContainer().
			SetLogger(logger).
			Build()
		Expect(err).ToNot(HaveOccurred())
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		Expect(broker.Start(startCtx)).To(Succeed())
		kafkaConfig, err = broker.Config()
		Expect(err).ToNot(HaveOccurred())
		// The tenant topics exist and have a leader before any watch starts. A topic
		// created while a watch is running races the broker's leader election, and a
		// consumer that starts in that window after its first event can fetch empty
		// forever. The publisher owns topic creation in production, so watches always
		// see settled topics. With the topics settled, a watch's consumers start before
		// the events are sent, and a send wakes their fetch.
		admin, err := sarama.NewClusterAdmin([]string{broker.Brokers()}, kafkaConfig)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(admin.Close)
		retention := "-1"
		for _, tenant := range []string{"tenant-a", "tenant-b", auth.SharedTenant, auth.SystemTenant} {
			err = admin.CreateTopic(DefaultEventTopicPrefix+tenant, &sarama.TopicDetail{
				NumPartitions:     1,
				ReplicationFactor: 1,
				ConfigEntries: map[string]*string{
					"retention.ms": &retention,
				},
			}, false)
			if err != nil {
				Expect(err).To(MatchError(sarama.ErrTopicAlreadyExists))
			}
		}
		settleClient, err := sarama.NewClient([]string{broker.Brokers()}, kafkaConfig)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(settleClient.Close)
		for _, tenant := range []string{"tenant-a", "tenant-b", auth.SharedTenant, auth.SystemTenant} {
			topic := DefaultEventTopicPrefix + tenant
			Eventually(func() error {
				return settleClient.RefreshMetadata(topic)
			}, 30*time.Second).Should(Succeed())
			Eventually(func() error {
				_, err := settleClient.Leader(topic, 0)
				return err
			}, 30*time.Second).Should(Succeed())
		}
		DeferCleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Minute)
			defer stopCancel()
			Expect(broker.Stop(stopCtx)).To(Succeed())
		})
	})

	BeforeEach(func() {
		config, err := broker.Config()
		Expect(err).ToNot(HaveOccurred())
		kafkaClient, err = sarama.NewClient([]string{broker.Brokers()}, config)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(kafkaClient.Close)
		producer, err = sarama.NewSyncProducerFromClient(kafkaClient)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)
	})

	It("Requires a Kafka configuration", func() {
		server, err := NewEventsServer().
			SetLogger(logger).
			SetKafkaBrokers(broker.Brokers()).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).To(MatchError("kafka configuration is mandatory"))
		Expect(server).To(BeNil())
	})

	It("Requires Kafka bootstrap brokers", func() {
		server, err := NewEventsServer().
			SetLogger(logger).
			SetKafkaConfig(kafkaConfig).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).To(MatchError("kafka brokers are mandatory"))
		Expect(server).To(BeNil())
	})

	// ensureTopic creates the tenant's event topic, matching the publisher's contract.
	ensureTopic := func(tenant string) {
		admin, err := sarama.NewClusterAdmin([]string{broker.Brokers()}, kafkaConfig)
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		DeferCleanup(admin.Close)
		retention := "-1"
		err = admin.CreateTopic(DefaultEventTopicPrefix+tenant, &sarama.TopicDetail{
			NumPartitions:     1,
			ReplicationFactor: 1,
			ConfigEntries: map[string]*string{
				"retention.ms": &retention,
			},
		}, false)
		if err != nil {
			ExpectWithOffset(1, err).To(MatchError(sarama.ErrTopicAlreadyExists))
		}
	}

	// sendEventToTopic lets tests verify filtering independently of publisher topic routing.
	sendEventToTopic := func(event *privatev1.Event, tenant string) {
		data, err := proto.Marshal(event)
		Expect(err).ToNot(HaveOccurred())
		topic := DefaultEventTopicPrefix + tenant
		ensureTopic(tenant)
		_, _, err = producer.SendMessage(&sarama.ProducerMessage{
			Topic: topic,
			Value: sarama.ByteEncoder(data),
		})
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
	}

	// sendEvent writes an event to the tenant topic selected from its payload metadata.
	sendEvent := func(event *privatev1.Event) {
		payloadOneof := event.ProtoReflect().Descriptor().Oneofs().ByName(eventsServerPayloadOneofField)
		payloadField := event.ProtoReflect().WhichOneof(payloadOneof)
		ExpectWithOffset(1, payloadField).ToNot(BeNil())
		payload := event.ProtoReflect().Get(payloadField).Message().Interface()
		metadataGetter, ok := payload.(interface {
			GetMetadata() *privatev1.Metadata
		})
		ExpectWithOffset(1, ok).To(BeTrue())
		sendEventToTopic(event, metadataGetter.GetMetadata().GetTenant())
	}

	// startServer creates a Kafka-backed events server behind a bufconn gRPC server.
	startServer := func(tenancy auth.TenancyLogic) (*EventsServer, publicv1.EventsClient) {
		eventsServer, err := NewEventsServer().
			SetLogger(logger).
			SetKafkaConfig(kafkaConfig).
			SetKafkaBrokers(broker.Brokers()).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(eventsServer.Close)

		// Create the gRPC server using bufconn:
		grpcListener := bufconn.Listen(1024 * 1024)
		grpcServer := grpc.NewServer()
		publicv1.RegisterEventsServer(grpcServer, eventsServer)
		go func() {
			defer GinkgoRecover()
			_ = grpcServer.Serve(grpcListener)
		}()
		DeferCleanup(grpcServer.Stop)

		// Create the gRPC connection using bufconn:
		grpcDialer := func(context.Context, string) (result net.Conn, err error) {
			result, err = grpcListener.Dial()
			return
		}
		grpcCredentials := insecure.NewCredentials()
		grpcConnection, err := grpc.NewClient(
			"passthrough://bufnet",
			grpc.WithContextDialer(grpcDialer),
			grpc.WithTransportCredentials(grpcCredentials),
		)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(grpcConnection.Close)

		return eventsServer, publicv1.NewEventsClient(grpcConnection)
	}

	// makeTenancy creates a mock tenancy logic returning the given visible tenants:
	makeTenancy := func(tenants ...string) *auth.MockTenancyLogic {
		builder := auth.NewVisibility()
		builder.AddVisibleTenants(auth.SharedTenant)
		for _, tenant := range tenants {
			builder.AddVisibleTenants(tenant)
		}
		visibility, err := builder.Build()
		Expect(err).ToNot(HaveOccurred())
		mock := auth.NewMockTenancyLogic(ctrl)
		defaultTenant := auth.SharedTenant
		if len(tenants) > 0 {
			defaultTenant = tenants[0]
		}
		mock.EXPECT().DetermineDefaultTenant(gomock.Any()).
			Return(defaultTenant, nil).
			AnyTimes()
		mock.EXPECT().DetermineVisibility(gomock.Any()).
			Return(visibility, nil).
			AnyTimes()
		return mock
	}

	// makeTenancyWithProject creates a mock tenancy logic returning visibility of the given tenant and named project:
	makeTenancyWithProject := func(tenant, project string) *auth.MockTenancyLogic {
		builder := auth.NewVisibility()
		builder.AddVisibleTenants(auth.SharedTenant)
		builder.SetSystemProjectsHidden(true)
		builder.AddVisibleProject(tenant, project)
		visibility, err := builder.Build()
		Expect(err).ToNot(HaveOccurred())
		mock := auth.NewMockTenancyLogic(ctrl)
		mock.EXPECT().DetermineDefaultTenant(gomock.Any()).
			Return(tenant, nil).
			AnyTimes()
		mock.EXPECT().DetermineVisibility(gomock.Any()).
			Return(visibility, nil).
			AnyTimes()
		return mock
	}

	makePlatformTenancy := func() *auth.MockTenancyLogic {
		mock := auth.NewMockTenancyLogic(ctrl)
		mock.EXPECT().DetermineDefaultTenant(gomock.Any()).Return(auth.SystemTenant, nil).AnyTimes()
		mock.EXPECT().DetermineVisibility(gomock.Any()).Return(auth.TotalVisibility(), nil).AnyTimes()
		return mock
	}

	// startWatch opens a Watch stream, waits for the subscription to be registered server-side, and returns a
	// collector that accumulates received events.
	startWatch := func(server *EventsServer, client publicv1.EventsClient) (collector *eventsCollector,
		cancel context.CancelFunc) {
		// Start the watch stream. Note that due to the way gRPC works, this will return immediately once the
		// transport is established, even though the subscription is not yet registered. That is why we need to
		// explicitly wait for the subscription to be registered.
		watchCtx, watchCancel := context.WithCancel(context.Background())
		watchStream, err := client.Watch(watchCtx, publicv1.EventsWatchRequest_builder{}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Start collecting events from the stream:
		watchCollector := &eventsCollector{}
		watchCollector.Collect(watchStream)

		// Wait for the subscription to be registered:
		Eventually(server.Subscriptions, 10*time.Second).Should(BeNumerically(">=", 1))

		// Return the collector and the context cancel function:
		collector = watchCollector
		cancel = watchCancel
		return
	}

	It("redacts retained Tenant events before public filtering and serving", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		watchCtx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		filter := "event.tenant.status.onboarded == false"
		watchStream, err := client.Watch(watchCtx, publicv1.EventsWatchRequest_builder{
			Filter: &filter,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		collector := &eventsCollector{}
		collector.Collect(watchStream)
		Eventually(server.Subscriptions, 10*time.Second).Should(BeNumerically(">=", 1))

		privateMessage := "private failure detail"
		conditionMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
		eventID := uuid.New()
		sendEvent(privatev1.Event_builder{
			Id:   eventID,
			Type: privatev1.EventType_EVENT_TYPE_OBJECT_UPDATED,
			Tenant: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
				Status: privatev1.TenantStatus_builder{
					Onboarded:        true,
					State:            privatev1.TenantState_TENANT_STATE_SYNCED,
					Message:          &privateMessage,
					IdpTenantName:    "idp-tenant",
					BreakGlassUserId: "breakglass-user",
					Conditions: []*privatev1.TenantCondition{
						privatev1.TenantCondition_builder{
							Type:    privatev1.TenantConditionType_TENANT_CONDITION_TYPE_STORAGE_READY,
							Status:  privatev1.ConditionStatus_CONDITION_STATUS_FALSE,
							Reason:  new("UnrecognizedReason"),
							Message: &conditionMessage,
						}.Build(),
					},
				}.Build(),
			}.Build(),
		}.Build())

		Eventually(collector.Events, 10*time.Second).Should(HaveLen(1))
		event := collector.Events()[0]
		Expect(event.GetId()).To(Equal(eventID))
		want := publicv1.TenantStatus_builder{Onboarded: false}.Build()
		Expect(proto.Equal(event.GetTenant().GetStatus(), want)).To(BeTrue())
	})

	It("Delivers events when tenant is visible", func() {
		// Send an event for a visible tenant:
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		timestamp := timestamppb.New(time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC))
		eventID := uuid.New()
		sendEvent(
			privatev1.Event_builder{
				Id:        eventID,
				Type:      privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Timestamp: timestamp,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till there is one event in the collector:
		Eventually(collector.Events, 10*time.Second).Should(HaveLen(1))

		// Verify that the event is for the visible tenant:
		Expect(collector.Events()[0].GetId()).To(Equal(eventID))
		Expect(collector.Events()[0].GetCluster().GetMetadata().GetTenant()).To(Equal("tenant-a"))
		Expect(collector.Events()[0].GetTimestamp().AsTime()).To(Equal(timestamp.AsTime()))
	})

	It("Delivers events from the shared tenant", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(privatev1.Event_builder{
			Id:   uuid.New(),
			Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
			}.Build(),
		}.Build())

		Eventually(collector.Events, 10*time.Second).Should(HaveLen(1))
		Expect(collector.Events()[0].GetCluster().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
	})

	It("Filters WorkloadCluster events from public watchers", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(privatev1.Event_builder{
			Id:   uuid.New(),
			Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			WorkloadCluster: privatev1.WorkloadCluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
			}.Build(),
		}.Build())

		publicEventID := uuid.New()
		sendEvent(privatev1.Event_builder{
			Id:   publicEventID,
			Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: auth.SharedTenant}.Build(),
			}.Build(),
		}.Build())

		Eventually(collector.Events, 10*time.Second).Should(HaveLen(1))
		Expect(collector.Events()[0].GetId()).To(Equal(publicEventID))
	})

	It("Consumes only the user and shared tenant topics", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		_, cancel := startWatch(server, client)
		defer cancel()

		server.subscriptionsMutex.Lock()
		defer server.subscriptionsMutex.Unlock()
		Expect(server.subscriptions).To(HaveLen(1))
		for subscription := range server.subscriptions {
			Expect(subscription.topics).To(ConsistOf(
				DefaultEventTopicPrefix+"tenant-a",
				DefaultEventTopicPrefix+auth.SharedTenant,
			))
		}
	})

	It("Filters out events when tenant is not visible", func() {
		server, client := startServer(makeTenancy("tenant-b"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)
		Consistently(collector.Events, time.Second).Should(BeEmpty())
	})

	It("Delivers only visible events when multiple are sent", func() {
		// Send two events, one for a visible tenant and one for a non-visible tenant:
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-b",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till there is one event in the collector:
		Eventually(collector.Events, time.Second).Should(HaveLen(1))
		Expect(collector.Events()[0].GetCluster().GetMetadata().GetTenant()).To(Equal("tenant-a"))

		// Verify that no more events are delivered:
		Consistently(collector.Events, time.Second).Should(HaveLen(1))
	})

	It("Delivers events when project is visible", func() {
		// Send an event for a visible project:
		server, client := startServer(makeTenancyWithProject("tenant-a", "project-x"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: "project-x",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till there is one event in the collector:
		Eventually(collector.Events, time.Second).Should(HaveLen(1))

		// Verify that the event is for the visible project:
		Expect(collector.Events()[0].GetCluster().GetMetadata().GetProject()).To(Equal("project-x"))
	})

	It("Filters out events when project is not visible", func() {
		server, client := startServer(makeTenancyWithProject("tenant-a", "project-y"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant:  "tenant-a",
						Project: "project-x",
					}.Build(),
				}.Build(),
			}.Build(),
		)
		Consistently(collector.Events, time.Second).Should(BeEmpty())
	})

	It("suppresses reserved-project events while delivering same-partition visible controls in order", func() {
		server, client := startServer(makeTenancyWithProject("tenant-a", "apps"))
		collector, cancel := startWatch(server, client)
		defer cancel()

		reservedProjectID := uuid.New()
		reservedDescendantID := uuid.New()
		protectedID := uuid.New()
		systemTenantID := uuid.New()
		firstControlID := uuid.New()
		secondControlID := uuid.New()
		sendEvent(privatev1.Event_builder{
			Id: reservedProjectID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Project: privatev1.Project_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-a",
					Name:   auth.SystemProjectName,
				}.Build(),
			}.Build(),
		}.Build())
		sendEvent(privatev1.Event_builder{
			Id: protectedID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a", Project: "system"}.Build(),
			}.Build(),
		}.Build())
		sendEvent(privatev1.Event_builder{
			Id: reservedDescendantID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a", Project: "system.workloads"}.Build(),
			}.Build(),
		}.Build())
		// The production publisher routes this payload to the system topic, which
		// the tenant Watch does not subscribe to. Place it on the tenant topic here
		// to exercise the visibility gate for the built-in system tenant payload.
		sendEventToTopic(privatev1.Event_builder{
			Id: systemTenantID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: auth.SystemTenant}.Build(),
			}.Build(),
		}.Build(), "tenant-a")
		sendEvent(privatev1.Event_builder{
			Id: firstControlID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a", Project: "apps"}.Build(),
			}.Build(),
		}.Build())
		sendEvent(privatev1.Event_builder{
			Id: secondControlID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a", Project: "apps"}.Build(),
			}.Build(),
		}.Build())

		Eventually(collector.Events, 5*time.Second).Should(HaveLen(2))
		Expect(collector.Events()[0].GetId()).To(Equal(firstControlID))
		Expect(collector.Events()[1].GetId()).To(Equal(secondControlID))
		Consistently(collector.Events, time.Second).Should(HaveLen(2))
	})

	It("uses total Visibility for system-tenant events and still redacts protected Secret references", func() {
		server, client := startServer(makePlatformTenancy())
		server.mapper.secretReferenceBatchLookup = func(
			_ context.Context,
			requests []secretReferenceLookupRequest,
		) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error) {
			results := make(map[secretReferenceLookupRequest]secretReferenceLookupResult, len(requests))
			for _, request := range requests {
				results[request] = secretReferenceLookupResult{resolved: &references.ResolvedRef{
					ID: request.id, Name: request.name, Tenant: request.tenant, Project: request.project,
				}}
			}
			return results, nil
		}
		collector, cancel := startWatch(server, client)
		defer cancel()

		eventID := uuid.New()
		sendEventToTopic(privatev1.Event_builder{
			Id: eventID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: auth.SystemTenant}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SshKey: privatev1.SecretReference_builder{
						Id: "reserved-secret-id", Name: "reserved-secret",
						Tenant: "tenant-a", Project: "system",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build(), auth.SystemTenant)

		Eventually(collector.Events, 5*time.Second).Should(HaveLen(1))
		platformEvent := collector.Events()[0]
		Expect(platformEvent.GetId()).To(Equal(eventID))
		Expect(platformEvent.GetCluster().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
		Expect(platformEvent.GetCluster().GetSpec().GetSshKey().GetId()).To(BeEmpty())
		Expect(platformEvent.GetCluster().GetSpec().GetSshKey().GetName()).To(BeEmpty())
		Expect(platformEvent.GetCluster().GetSpec().GetSshKey().GetTenant()).To(BeEmpty())
		Expect(platformEvent.GetCluster().GetSpec().GetSshKey().GetProject()).To(BeEmpty())
	})

	It("redacts Secret references into the reserved project and built-in system tenant", func() {
		server, client := startServer(makeTenancyWithProject("tenant-a", "apps"))
		server.mapper.secretReferenceBatchLookup = func(
			_ context.Context,
			requests []secretReferenceLookupRequest,
		) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error) {
			results := make(map[secretReferenceLookupRequest]secretReferenceLookupResult, len(requests))
			for _, request := range requests {
				resolved := &references.ResolvedRef{
					ID: request.id, Name: request.name, Tenant: request.tenant, Project: request.project,
				}
				if request.id == "reserved-secret-id" {
					resolved.Tenant = "tenant-a"
					resolved.Project = "system"
				}
				if request.id == "reserved-descendant-secret-id" {
					resolved.Tenant = "tenant-a"
					resolved.Project = "system.workloads"
				}
				if request.id == "system-secret-id" {
					resolved.Tenant = auth.SystemTenant
					resolved.Project = "internal"
				}
				results[request] = secretReferenceLookupResult{resolved: resolved}
			}
			return results, nil
		}
		collector, cancel := startWatch(server, client)
		defer cancel()

		for _, reference := range []*privatev1.SecretReference{
			privatev1.SecretReference_builder{
				Id: "reserved-secret-id", Name: "reserved-secret", Project: "system",
			}.Build(),
			privatev1.SecretReference_builder{
				Id: "reserved-descendant-secret-id", Name: "nested-secret", Project: "system.workloads",
			}.Build(),
			privatev1.SecretReference_builder{
				Id: "system-secret-id", Name: "system-secret", Project: "internal", Tenant: auth.SystemTenant,
			}.Build(),
		} {
			sendEvent(privatev1.Event_builder{
				Id: uuid.New(), Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id:       uuid.New(),
					Metadata: privatev1.Metadata_builder{Tenant: "tenant-a", Project: "apps"}.Build(),
					Spec:     privatev1.ClusterSpec_builder{SshKey: reference}.Build(),
				}.Build(),
			}.Build())
		}

		Eventually(func() bool { return collector.Err() != nil || len(collector.Events()) > 0 }, 5*time.Second).Should(BeTrue())
		Expect(collector.Err()).ToNot(HaveOccurred())
		Eventually(collector.Events, 5*time.Second).Should(HaveLen(3))
		for _, event := range collector.Events() {
			Expect(event.GetCluster().GetSpec().GetSshKey()).ToNot(BeNil())
			Expect(event.GetCluster().GetSpec().GetSshKey().GetId()).To(BeEmpty())
			Expect(event.GetCluster().GetSpec().GetSshKey().GetName()).To(BeEmpty())
			Expect(event.GetCluster().GetSpec().GetSshKey().GetProject()).To(BeEmpty())
			Expect(event.GetCluster().GetSpec().GetSshKey().GetTenant()).To(BeEmpty())
		}
	})

	It("withholds an event when Secret metadata lookup fails and continues the watch", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		server.mapper.secretReferenceBatchLookup = func(
			context.Context,
			[]secretReferenceLookupRequest,
		) (map[secretReferenceLookupRequest]secretReferenceLookupResult, error) {
			return nil, errors.New("metadata database unavailable")
		}
		collector, cancel := startWatch(server, client)
		defer cancel()

		withUnresolvedReferenceID := uuid.New()
		controlID := uuid.New()
		sendEvent(privatev1.Event_builder{
			Id: withUnresolvedReferenceID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
				Spec: privatev1.ClusterSpec_builder{
					SshKey: privatev1.SecretReference_builder{Id: "unresolved-secret-id"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		sendEvent(privatev1.Event_builder{
			Id: controlID, Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id:       uuid.New(),
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
			}.Build(),
		}.Build())

		Eventually(collector.Events, 5*time.Second).Should(HaveLen(1))
		Expect(collector.Events()[0].GetId()).To(Equal(controlID))
		Consistently(collector.Events, time.Second).Should(HaveLen(1))
	})

	It("evaluates filters against the public metadata projection", func() {
		server, client := startServer(makeTenancy("tenant-a"))
		watchCtx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		stream, err := client.Watch(watchCtx, publicv1.EventsWatchRequest_builder{
			Filter: new("event.cluster.metadata.labels == {'ordinary': 'visible'}"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		collector := &eventsCollector{}
		collector.Collect(stream)
		Eventually(server.Subscriptions, 10*time.Second).Should(BeNumerically(">=", 1))

		privateEvent := privatev1.Event_builder{
			Id:   uuid.New(),
			Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
			Cluster: privatev1.Cluster_builder{
				Id: uuid.New(),
				Metadata: privatev1.Metadata_builder{
					Tenant: "tenant-a",
					Labels: map[string]string{
						"admin.osac.openshift.io/managed": "system",
						"ordinary":                        "visible",
					},
				}.Build(),
			}.Build(),
		}.Build()
		sendEvent(privateEvent)
		changedPrivateEvent := proto.Clone(privateEvent).(*privatev1.Event)
		changedPrivateEvent.SetId(uuid.New())
		changedPrivateEvent.GetCluster().GetMetadata().SetLabels(map[string]string{
			"admin.osac.openshift.io/managed": "changed",
			"ordinary":                        "visible",
		})
		sendEvent(changedPrivateEvent)

		Eventually(collector.Events, 5*time.Second).Should(HaveLen(2))
		for _, publicEvent := range collector.Events() {
			publicLabels := publicEvent.GetCluster().GetMetadata().GetLabels()
			Expect(publicLabels).To(Equal(map[string]string{"ordinary": "visible"}))
		}
		Expect(privateEvent.GetCluster().GetMetadata().GetLabels()).To(HaveKeyWithValue(
			"admin.osac.openshift.io/managed", "system",
		))
		Expect(changedPrivateEvent.GetCluster().GetMetadata().GetLabels()).To(HaveKeyWithValue(
			"admin.osac.openshift.io/managed", "changed",
		))
	})

	It("Delivers event with cluster payload", func() {
		// Send an event with cluster payload:
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				Cluster: privatev1.Cluster_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till the event is delivered:
		Eventually(collector.Events, time.Second).Should(HaveLen(1))

		// Verify that the payload of the event is a cluster:
		Expect(collector.Events()[0].HasCluster()).To(BeTrue())
	})

	It("Delivers event with compute instance payload", func() {
		// Send an event with compute instance payload:
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				ComputeInstance: privatev1.ComputeInstance_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till the event is delivered:
		Eventually(collector.Events, time.Second).Should(HaveLen(1))

		// Verify that the payload of the event is a compute instance:
		Expect(collector.Events()[0].HasComputeInstance()).To(BeTrue())
	})

	It("Delivers event with bare metal instance payload", func() {
		// Send an event with bare metal instance payload:
		server, client := startServer(makeTenancy("tenant-a"))
		collector, cancel := startWatch(server, client)
		defer cancel()
		sendEvent(
			privatev1.Event_builder{
				Id:   uuid.New(),
				Type: privatev1.EventType_EVENT_TYPE_OBJECT_CREATED,
				BareMetalInstance: privatev1.BareMetalInstance_builder{
					Id: uuid.New(),
					Metadata: privatev1.Metadata_builder{
						Tenant: "tenant-a",
					}.Build(),
				}.Build(),
			}.Build(),
		)

		// Wait till the event is delivered:
		Eventually(collector.Events, time.Second).Should(HaveLen(1))

		// Verify that the payload of the event is a bare metal instance:
		Expect(collector.Events()[0].HasBareMetalInstance()).To(BeTrue())
	})

	// SECURITY: EventsServer.Watch uses its own CEL environment (createCelEnv, scoped to *publicv1.Event), entirely
	// separate from FilterTranslator/GenericServer/GenericDAO's public-filter-oracle fix. This is the only
	// regression coverage confirming that environment stays scoped to the public Event message.
	It("Rejects a filter referencing the private-only hub field", func() {
		_, client := startServer(makeTenancy("tenant-a"))

		// The server-streaming call returns immediately, before the server handler has run (see startWatch above),
		// so the filter-compile failure surfaces on the first Recv, not on Watch itself:
		watchStream, err := client.Watch(context.Background(), publicv1.EventsWatchRequest_builder{
			Filter: new("has(event.hub)"),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = watchStream.Recv()
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("rejects reserved metadata references when a public watch is opened", func() {
		_, client := startServer(makeTenancy("tenant-a"))
		watchCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		watchStream, err := client.Watch(watchCtx, publicv1.EventsWatchRequest_builder{
			Filter: new(`event.cluster.metadata.labels['admin.osac.openshift.io/managed'] == 'system'`),
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		_, err = watchStream.Recv()
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
	})

	It("rejects reserved label and annotation references throughout watch predicates", func() {
		server, _ := startServer(makeTenancy("tenant-a"))
		for _, filter := range []string{
			`event.cluster.metadata.labels['admin.osac.openshift.io/managed'] == 'system'`,
			`'controller.admin.osac.openshift.io/managed' in event.cluster.metadata.annotations`,
			`event.id == 'known' && event.cluster.metadata.annotations['admin.osac.openshift.io/managed'] != 'system'`,
		} {
			_, err := server.compileFilter(context.Background(), filter)
			Expect(err).To(MatchError(ContainSubstring("reserved metadata key")), "filter %q", filter)
		}
	})
})
