/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers_test

import (
	"context"
	"log/slog"
	"net"
	"time"

	"github.com/IBM/sarama"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private events server", Ordered, func() {
	var (
		broker     *kafka.Container
		testLogger *slog.Logger
	)

	BeforeAll(func() {
		var err error
		testLogger = slog.New(slog.NewTextHandler(GinkgoWriter, nil))
		startCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		broker, err = kafka.NewContainer().
			SetLogger(testLogger).
			Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(broker.Start(startCtx)).To(Succeed())
		DeferCleanup(func() {
			stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Minute)
			defer stopCancel()
			Expect(broker.Stop(stopCtx)).To(Succeed())
		})
	})

	newKafkaConfig := func() *sarama.Config {
		config, err := broker.Config()
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		return config
	}

	startServer := func() privatev1.EventsClient {
		server, err := servers.NewPrivateEventsServer().
			SetLogger(testLogger).
			SetKafkaConfig(newKafkaConfig()).
			SetKafkaBrokers(broker.Brokers()).
			Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(server.Close)

		listener := bufconn.Listen(1024 * 1024)
		grpcServer := grpc.NewServer()
		privatev1.RegisterEventsServer(grpcServer, server)
		go func() {
			defer GinkgoRecover()
			Expect(grpcServer.Serve(listener)).To(Or(Succeed(), MatchError(grpc.ErrServerStopped)))
		}()
		DeferCleanup(func() {
			grpcServer.Stop()
			Expect(listener.Close()).To(Succeed())
		})

		connection, err := grpc.NewClient(
			"passthrough:///bufconn",
			grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) {
				return listener.Dial()
			}),
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(connection.Close)
		return privatev1.NewEventsClient(connection)
	}

	newClient := func() sarama.Client {
		client, err := sarama.NewClient([]string{broker.Brokers()}, newKafkaConfig())
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(client.Close)
		return client
	}

	// createTopic creates the topic explicitly and waits until the client sees it. The Kafka configuration used by the
	// tests disables auto-creation, so producing to a missing topic fails instead of creating it.
	createTopic := func(client sarama.Client, topic string) {
		admin, err := sarama.NewClusterAdmin([]string{broker.Brokers()}, newKafkaConfig())
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		DeferCleanup(admin.Close)
		ExpectWithOffset(1, admin.CreateTopic(topic, &sarama.TopicDetail{
			NumPartitions:     1,
			ReplicationFactor: 1,
		}, false)).To(Succeed())
		ExpectWithOffset(1, client.RefreshMetadata(topic)).To(Succeed())
	}

	sendEvent := func(producer sarama.SyncProducer, topic string, event *privatev1.Event) {
		data, err := proto.Marshal(event)
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
		_, _, err = producer.SendMessage(&sarama.ProducerMessage{
			Topic: topic,
			Value: sarama.ByteEncoder(data),
		})
		ExpectWithOffset(1, err).ToNot(HaveOccurred())
	}

	It("requires Kafka configuration", func() {
		server, err := servers.NewPrivateEventsServer().
			SetLogger(testLogger).
			Build()
		Expect(err).To(MatchError("kafka configuration is mandatory"))
		Expect(server).To(BeNil())
	})

	It("consumes, filters and streams Kafka events without changing the Watch request or event ID", func() {
		client := newClient()
		eventsClient := startServer()
		producer, err := sarama.NewSyncProducerFromClient(client)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)
		topic := servers.DefaultEventTopicPrefix + "private-watch-" + uuid.New()
		createTopic(client, topic)

		// Existing topics begin at the newest offset, so this seed event must not be replayed to the new subscription.
		sendEvent(producer, topic, privatev1.Event_builder{
			Project: privatev1.Project_builder{Id: "seed"}.Build(),
		}.Build())

		watchCtx, cancel := context.WithCancel(context.Background())
		filter := "has(event.cluster)"
		stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{Filter: &filter})
		Expect(err).ToNot(HaveOccurred())
		responses := make(chan *privatev1.EventsWatchResponse, 2)
		receiveErrors := make(chan error, 1)
		go func() {
			for {
				response, receiveErr := stream.Recv()
				if receiveErr != nil {
					receiveErrors <- receiveErr
					return
				}
				responses <- response
			}
		}()

		// Establish that the subscription is active using only its streamed response. Retrying the publish avoids
		// depending on consumer implementation details while Kafka metadata and the partition consumer initialize.
		warmup := privatev1.Event_builder{
			Cluster: privatev1.Cluster_builder{Id: "warmup"}.Build(),
		}.Build()
		var response *privatev1.EventsWatchResponse
		Eventually(func() bool {
			sendEvent(producer, topic, warmup)
			select {
			case response = <-responses:
				return true
			case <-time.After(100 * time.Millisecond):
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
		Expect(response.GetEvent().GetCluster().GetId()).To(Equal("warmup"))

		rejected := privatev1.Event_builder{
			Project: privatev1.Project_builder{Id: "rejected"}.Build(),
		}.Build()
		accepted := privatev1.Event_builder{
			Id:      "accepted-event-id",
			Cluster: privatev1.Cluster_builder{Id: "accepted"}.Build(),
		}.Build()
		sendEvent(producer, topic, rejected)
		sendEvent(producer, topic, accepted)

		Eventually(func() bool {
			select {
			case response = <-responses:
				return response.GetEvent().GetCluster().GetId() == "accepted"
			default:
				return false
			}
		}, 10*time.Second).Should(BeTrue())
		Expect(response.GetEvent().GetId()).To(Equal("accepted-event-id"))
		Consistently(responses).ShouldNot(Receive())

		cancel()
		Eventually(receiveErrors).Should(Receive())
	})

	DescribeTable("streams actor references unchanged",
		func(actor *privatev1.EventActor) {
			client := newClient()
			eventsClient := startServer()
			producer, err := sarama.NewSyncProducerFromClient(client)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(producer.Close)
			topic := servers.DefaultEventTopicPrefix + "private-watch-actor-" + uuid.New()
			createTopic(client, topic)

			sendEvent(producer, topic, privatev1.Event_builder{
				Project: privatev1.Project_builder{Id: "seed"}.Build(),
			}.Build())

			watchCtx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)
			stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{})
			Expect(err).ToNot(HaveOccurred())
			responses := make(chan *privatev1.EventsWatchResponse, 2)
			receiveErrors := make(chan error, 1)
			go func() {
				for {
					response, receiveErr := stream.Recv()
					if receiveErr != nil {
						receiveErrors <- receiveErr
						return
					}
					responses <- response
				}
			}()

			warmup := privatev1.Event_builder{
				Cluster: privatev1.Cluster_builder{Id: "warmup"}.Build(),
			}.Build()
			var response *privatev1.EventsWatchResponse
			Eventually(func() bool {
				sendEvent(producer, topic, warmup)
				select {
				case response = <-responses:
					return true
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
					return false
				case <-time.After(100 * time.Millisecond):
					return false
				}
			}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
			Expect(response.GetEvent().GetCluster().GetId()).To(Equal("warmup"))

			event := privatev1.Event_builder{
				Id:      "actor-event-id",
				Actor:   actor,
				Cluster: privatev1.Cluster_builder{Id: "actor-payload"}.Build(),
			}.Build()
			sendEvent(producer, topic, event)
			Eventually(func() bool {
				select {
				case response = <-responses:
					return response.GetEvent().GetId() == event.GetId()
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
					return false
				default:
					return false
				}
			}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

			Expect(proto.Equal(response.GetEvent().GetActor(), actor)).To(BeTrue())
			Expect(response.GetEvent().GetId()).To(Equal(event.GetId()))
			Expect(response.GetEvent().GetCluster().GetId()).To(Equal("actor-payload"))
			if actor.GetUser() != nil {
				Expect(response.GetEvent().GetActor().GetUser()).ToNot(BeNil())
				Expect(response.GetEvent().GetActor().GetServiceAccount()).To(BeNil())
			} else {
				Expect(response.GetEvent().GetActor().GetUser()).To(BeNil())
				Expect(response.GetEvent().GetActor().GetServiceAccount()).ToNot(BeNil())
			}
		},
		Entry("user reference", privatev1.EventActor_builder{
			User: privatev1.UserReference_builder{
				Id:     "user-id",
				Name:   "alice",
				Tenant: "tenant-a",
			}.Build(),
		}.Build()),
		Entry("service-account reference", privatev1.EventActor_builder{
			ServiceAccount: privatev1.ServiceAccountReference_builder{
				Id:     "service-account-id",
				Name:   "automation",
				Tenant: "system",
			}.Build(),
		}.Build()),
	)

	DescribeTable("filters private events by actor fields",
		func(filter string, matchingActor, nonmatchingActor *privatev1.EventActor) {
			client := newClient()
			eventsClient := startServer()
			producer, err := sarama.NewSyncProducerFromClient(client)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(producer.Close)
			topic := servers.DefaultEventTopicPrefix + "private-watch-actor-filter-" + uuid.New()
			createTopic(client, topic)

			sendEvent(producer, topic, privatev1.Event_builder{
				Project: privatev1.Project_builder{Id: "seed"}.Build(),
			}.Build())

			watchCtx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)
			stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{Filter: &filter})
			Expect(err).ToNot(HaveOccurred())
			responses := make(chan *privatev1.EventsWatchResponse, 2)
			receiveErrors := make(chan error, 1)
			go func() {
				for {
					response, receiveErr := stream.Recv()
					if receiveErr != nil {
						receiveErrors <- receiveErr
						return
					}
					responses <- response
				}
			}()

			warmup := privatev1.Event_builder{
				Id:      "actor-filter-warmup",
				Actor:   matchingActor,
				Cluster: privatev1.Cluster_builder{Id: "warmup"}.Build(),
			}.Build()
			var response *privatev1.EventsWatchResponse
			Eventually(func() bool {
				sendEvent(producer, topic, warmup)
				select {
				case response = <-responses:
					return response.GetEvent().GetId() == warmup.GetId()
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
					return false
				case <-time.After(100 * time.Millisecond):
					return false
				}
			}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

			// Drain any repeated readiness events before checking filter results.
			barrier := privatev1.Event_builder{
				Id:      "actor-filter-barrier",
				Actor:   matchingActor,
				Cluster: privatev1.Cluster_builder{Id: "barrier"}.Build(),
			}.Build()
			sendEvent(producer, topic, barrier)
			Eventually(func() bool {
				select {
				case response = <-responses:
					if response.GetEvent().GetId() == barrier.GetId() {
						return true
					}
					Expect(response.GetEvent().GetId()).To(Equal(warmup.GetId()))
					return false
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
					return false
				default:
					return false
				}
			}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

			nonmatching := privatev1.Event_builder{
				Id:      "nonmatching-actor-event",
				Actor:   nonmatchingActor,
				Cluster: privatev1.Cluster_builder{Id: "nonmatching"}.Build(),
			}.Build()
			actorless := privatev1.Event_builder{
				Id:      "actorless-filtered-event",
				Cluster: privatev1.Cluster_builder{Id: "actorless"}.Build(),
			}.Build()
			matching := privatev1.Event_builder{
				Id:      "matching-actor-event",
				Actor:   matchingActor,
				Cluster: privatev1.Cluster_builder{Id: "matching"}.Build(),
			}.Build()
			sendEvent(producer, topic, nonmatching)
			sendEvent(producer, topic, actorless)
			sendEvent(producer, topic, matching)

			Eventually(func() bool {
				select {
				case response = <-responses:
					return true
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
					return false
				default:
					return false
				}
			}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
			Expect(response.GetEvent().GetId()).To(Equal(matching.GetId()))
			Expect(proto.Equal(response.GetEvent().GetActor(), matchingActor)).To(BeTrue())
			Expect(response.GetEvent().GetCluster().GetId()).To(Equal("matching"))
			Consistently(responses).ShouldNot(Receive())
		},
		Entry("user name", `event.actor.user.name == "alice"`, privatev1.EventActor_builder{
			User: privatev1.UserReference_builder{
				Id:      "user-id",
				Name:    "alice",
				Project: "project-a",
				Tenant:  "tenant-a",
			}.Build(),
		}.Build(), privatev1.EventActor_builder{
			User: privatev1.UserReference_builder{
				Id:      "other-user-id",
				Name:    "bob",
				Project: "project-b",
				Tenant:  "tenant-a",
			}.Build(),
		}.Build()),
		Entry("service-account tenant", `event.actor.service_account.tenant == "system"`, privatev1.EventActor_builder{
			ServiceAccount: privatev1.ServiceAccountReference_builder{
				Id:      "service-account-id",
				Name:    "automation",
				Project: "platform",
				Tenant:  "system",
			}.Build(),
		}.Build(), privatev1.EventActor_builder{
			ServiceAccount: privatev1.ServiceAccountReference_builder{
				Id:      "other-service-account-id",
				Name:    "automation",
				Project: "customer",
				Tenant:  "ordinary",
			}.Build(),
		}.Build()),
	)

	It("redacts retained Tenant events before filtering and serving", func() {
		client := newClient()
		eventsClient := startServer()
		producer, err := sarama.NewSyncProducerFromClient(client)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)
		topic := servers.DefaultEventTopicPrefix + "private-watch-tenant-redaction-" + uuid.New()
		createTopic(client, topic)

		watchCtx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		filter := "event.tenant.status.onboarded == false"
		stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{Filter: &filter})
		Expect(err).ToNot(HaveOccurred())
		responses := make(chan *privatev1.EventsWatchResponse, 2)
		receiveErrors := make(chan error, 1)
		go func() {
			for {
				response, receiveErr := stream.Recv()
				if receiveErr != nil {
					receiveErrors <- receiveErr
					return
				}
				responses <- response
			}
		}()

		warmup := privatev1.Event_builder{
			Id: "tenant-redaction-warmup",
			Tenant: privatev1.Tenant_builder{
				Metadata: privatev1.Metadata_builder{Tenant: "tenant-a"}.Build(),
				Status:   privatev1.TenantStatus_builder{Onboarded: false}.Build(),
			}.Build(),
		}.Build()
		var response *privatev1.EventsWatchResponse
		Eventually(func() bool {
			sendEvent(producer, topic, warmup)
			select {
			case response = <-responses:
				return response.GetEvent().GetId() == warmup.GetId()
			case receiveErr := <-receiveErrors:
				Expect(receiveErr).ToNot(HaveOccurred())
				return false
			case <-time.After(100 * time.Millisecond):
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

		privateMessage := "private failure detail"
		conditionMessage := "https://backend.example.test/response?token=fixtureUnsafeMessage"
		retained := privatev1.Event_builder{
			Id: "tenant-redaction-retained",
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
		}.Build()
		sendEvent(producer, topic, retained)

		Eventually(func() bool {
			select {
			case response = <-responses:
				return response.GetEvent().GetId() == retained.GetId()
			case receiveErr := <-receiveErrors:
				Expect(receiveErr).ToNot(HaveOccurred())
				return false
			default:
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
		want := privatev1.TenantStatus_builder{Onboarded: false}.Build()
		Expect(proto.Equal(response.GetEvent().GetTenant().GetStatus(), want)).To(BeTrue())
	})

	It("streams actorless events when Watch has no filter", func() {
		client := newClient()
		eventsClient := startServer()
		producer, err := sarama.NewSyncProducerFromClient(client)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)
		topic := servers.DefaultEventTopicPrefix + "private-watch-actorless-" + uuid.New()
		createTopic(client, topic)

		sendEvent(producer, topic, privatev1.Event_builder{
			Project: privatev1.Project_builder{Id: "seed"}.Build(),
		}.Build())

		watchCtx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{})
		Expect(err).ToNot(HaveOccurred())
		responses := make(chan *privatev1.EventsWatchResponse, 2)
		receiveErrors := make(chan error, 1)
		go func() {
			for {
				response, receiveErr := stream.Recv()
				if receiveErr != nil {
					receiveErrors <- receiveErr
					return
				}
				responses <- response
			}
		}()

		warmup := privatev1.Event_builder{
			Id:      "actorless-warmup",
			Cluster: privatev1.Cluster_builder{Id: "warmup"}.Build(),
		}.Build()
		var response *privatev1.EventsWatchResponse
		Eventually(func() bool {
			sendEvent(producer, topic, warmup)
			select {
			case response = <-responses:
				return response.GetEvent().GetId() == warmup.GetId()
			case receiveErr := <-receiveErrors:
				Expect(receiveErr).ToNot(HaveOccurred())
				return false
			case <-time.After(100 * time.Millisecond):
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

		barrier := privatev1.Event_builder{
			Id:      "actorless-barrier",
			Cluster: privatev1.Cluster_builder{Id: "barrier"}.Build(),
		}.Build()
		sendEvent(producer, topic, barrier)
		Eventually(func() bool {
			select {
			case response = <-responses:
				if response.GetEvent().GetId() == barrier.GetId() {
					return true
				}
				Expect(response.GetEvent().GetId()).To(Equal(warmup.GetId()))
				return false
			case receiveErr := <-receiveErrors:
				Expect(receiveErr).ToNot(HaveOccurred())
				return false
			default:
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())

		actorless := privatev1.Event_builder{
			Id:      "actorless-event-id",
			Cluster: privatev1.Cluster_builder{Id: "actorless-payload"}.Build(),
		}.Build()
		sendEvent(producer, topic, actorless)
		Eventually(func() bool {
			select {
			case response = <-responses:
				return true
			case receiveErr := <-receiveErrors:
				Expect(receiveErr).ToNot(HaveOccurred())
				return false
			default:
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
		Expect(response.GetEvent().GetId()).To(Equal(actorless.GetId()))
		Expect(response.GetEvent().GetActor()).To(BeNil())
		Expect(response.GetEvent().GetCluster().GetId()).To(Equal("actorless-payload"))
		Consistently(responses).ShouldNot(Receive())
	})

	It("discovers an events topic created after Watch starts", func() {
		eventsClient := startServer()
		producerAdminClient := newClient()
		producer, err := sarama.NewSyncProducerFromClient(producerAdminClient)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)

		watchCtx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{})
		Expect(err).ToNot(HaveOccurred())
		responses := make(chan *privatev1.EventsWatchResponse, 1)
		receiveErrors := make(chan error, 1)
		go func() {
			response, receiveErr := stream.Recv()
			if receiveErr != nil {
				receiveErrors <- receiveErr
				return
			}
			responses <- response
		}()

		topic := servers.DefaultEventTopicPrefix + "private-watch-new-" + uuid.New()
		// Keep topic creation and production separate from the server client so its watcher must discover the topic.
		createTopic(producerAdminClient, topic)

		event := privatev1.Event_builder{
			Cluster: privatev1.Cluster_builder{Id: "new-topic"}.Build(),
		}.Build()
		var response *privatev1.EventsWatchResponse
		Eventually(func() bool {
			sendEvent(producer, topic, event)
			select {
			case response = <-responses:
				return true
			case err = <-receiveErrors:
				Expect(err).ToNot(HaveOccurred())
				return false
			case <-time.After(100 * time.Millisecond):
				return false
			}
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
		Expect(response.GetEvent().GetCluster().GetId()).To(Equal("new-topic"))
	})

	It("streams the same event to concurrent subscriptions", func() {
		client := newClient()
		eventsClient := startServer()
		producer, err := sarama.NewSyncProducerFromClient(client)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(producer.Close)
		topic := servers.DefaultEventTopicPrefix + "private-watch-shared-" + uuid.New()

		// Ensure that the topic and a pre-existing event exist before the subscriptions start.
		createTopic(client, topic)
		sendEvent(producer, topic, privatev1.Event_builder{
			Cluster: privatev1.Cluster_builder{Id: "seed"}.Build(),
		}.Build())

		responses := []chan *privatev1.EventsWatchResponse{
			make(chan *privatev1.EventsWatchResponse, 1),
			make(chan *privatev1.EventsWatchResponse, 1),
		}
		receiveErrors := make(chan error, len(responses))
		for i := range responses {
			watchCtx, cancel := context.WithCancel(context.Background())
			DeferCleanup(cancel)
			stream, err := eventsClient.Watch(watchCtx, &privatev1.EventsWatchRequest{})
			Expect(err).ToNot(HaveOccurred())
			go func() {
				response, receiveErr := stream.Recv()
				if receiveErr != nil {
					receiveErrors <- receiveErr
					return
				}
				responses[i] <- response
			}()
		}

		event := privatev1.Event_builder{
			Cluster: privatev1.Cluster_builder{Id: "shared"}.Build(),
		}.Build()
		received := make([]bool, len(responses))
		Eventually(func() bool {
			sendEvent(producer, topic, event)
			for i := range responses {
				select {
				case response := <-responses[i]:
					Expect(response.GetEvent().GetCluster().GetId()).To(Equal("shared"))
					received[i] = true
				case receiveErr := <-receiveErrors:
					Expect(receiveErr).ToNot(HaveOccurred())
				default:
				}
			}
			return received[0] && received[1]
		}, 10*time.Second, 200*time.Millisecond).Should(BeTrue())
	})

	It("rejects an invalid filter", func() {
		eventsClient := startServer()
		filter := "event.cluster =="
		stream, err := eventsClient.Watch(context.Background(), &privatev1.EventsWatchRequest{Filter: &filter})
		Expect(err).ToNot(HaveOccurred())
		_, err = stream.Recv()
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})
})
