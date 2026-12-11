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
	"fmt"
	"sync/atomic"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private notification subscriptions server", func() {
	const webhookURL = "https://8.8.8.8/osac-hooks/unit"

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(&mockPrivateSecretsServer{}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if secrets server is not set", func() {
			server, err := NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("secrets server is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Signing-secret cleanup", func() {
		var (
			server       *PrivateNotificationSubscriptionsServer
			createdIDs   []string
			deletedIDs   []string
			createSeq    atomic.Uint64
			secretsMock  *mockPrivateSecretsServer
			subscription func(name string) *privatev1.NotificationSubscription
		)

		BeforeEach(func() {
			createdIDs = nil
			deletedIDs = nil
			createSeq.Store(0)
			secretsMock = &mockPrivateSecretsServer{
				createFunc: func(_ context.Context, req *privatev1.SecretsCreateRequest) (
					*privatev1.SecretsCreateResponse, error) {
					n := createSeq.Add(1)
					id := fmt.Sprintf("sec-%d", n)
					createdIDs = append(createdIDs, id)
					obj := req.GetObject()
					obj.SetId(id)
					if obj.GetMetadata() == nil {
						obj.SetMetadata(&privatev1.Metadata{})
					}
					if obj.GetMetadata().GetName() == "" {
						obj.GetMetadata().SetName(fmt.Sprintf("whsec-%d", n))
					}
					return privatev1.SecretsCreateResponse_builder{Object: obj}.Build(), nil
				},
				deleteFunc: func(_ context.Context, req *privatev1.SecretsDeleteRequest) (
					*privatev1.SecretsDeleteResponse, error) {
					deletedIDs = append(deletedIDs, req.GetId())
					return &privatev1.SecretsDeleteResponse{}, nil
				},
			}
			var err error
			server, err = NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(secretsMock).
				Build()
			Expect(err).ToNot(HaveOccurred())

			subscription = func(name string) *privatev1.NotificationSubscription {
				return privatev1.NotificationSubscription_builder{
					Metadata: privatev1.Metadata_builder{Name: name}.Build(),
					Spec: privatev1.NotificationSubscriptionSpec_builder{
						Channel: privatev1.NotificationSubscriptionChannel_builder{
							Type:   privatev1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
							Target: webhookURL,
						}.Build(),
						Filter: `this.spec.kind == NOTIFICATION_KIND_EVENT`,
					}.Build(),
				}.Build()
			}
		})

		It("does not delete a signing secret when create succeeds", func() {
			resp, err := server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: subscription("whsub-ok"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(resp.GetSigningSecret()).To(HavePrefix("whsec_"))
			Expect(createdIDs).To(HaveLen(1))
			Expect(deletedIDs).To(BeEmpty())
		})

		It("deletes the signing secret when create fails after secret creation", func() {
			_, err := server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: subscription("whsub-dup"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createdIDs).To(HaveLen(1))
			Expect(deletedIDs).To(BeEmpty())

			_, err = server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: subscription("whsub-dup"),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(status.Code(err)).To(Equal(codes.AlreadyExists))
			Expect(createdIDs).To(HaveLen(2))
			Expect(deletedIDs).To(Equal([]string{createdIDs[1]}))
		})

		It("does not delete when signing-secret creation itself fails", func() {
			secretsMock.createFunc = func(context.Context, *privatev1.SecretsCreateRequest) (
				*privatev1.SecretsCreateResponse, error) {
				return nil, status.Error(codes.Internal, "vault unavailable")
			}

			_, err := server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: subscription("whsub-secret-fail"),
			}.Build())
			Expect(err).To(HaveOccurred())
			Expect(deletedIDs).To(BeEmpty())
		})

		It("deletes the signing secret when the subscription is deleted", func() {
			created, err := server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: subscription("whsub-delete"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(createdIDs).To(HaveLen(1))

			_, err = server.Delete(ctx, privatev1.NotificationSubscriptionsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(deletedIDs).To(Equal(createdIDs))
		})
	})

	Describe("Update unpause clears auto_paused", func() {
		It("clears auto_paused on a mask-only spec.paused reset", func() {
			secretsMock := &mockPrivateSecretsServer{
				createFunc: func(_ context.Context, req *privatev1.SecretsCreateRequest) (
					*privatev1.SecretsCreateResponse, error) {
					obj := req.GetObject()
					obj.SetId("sec-unpause")
					if obj.GetMetadata() == nil {
						obj.SetMetadata(&privatev1.Metadata{})
					}
					if obj.GetMetadata().GetName() == "" {
						obj.GetMetadata().SetName("whsec-unpause")
					}
					return privatev1.SecretsCreateResponse_builder{Object: obj}.Build(), nil
				},
			}
			server, err := NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(secretsMock).
				Build()
			Expect(err).ToNot(HaveOccurred())

			created, err := server.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: privatev1.NotificationSubscription_builder{
					Metadata: privatev1.Metadata_builder{Name: "whsub-unpause"}.Build(),
					Spec: privatev1.NotificationSubscriptionSpec_builder{
						Channel: privatev1.NotificationSubscriptionChannel_builder{
							Type:   privatev1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
							Target: webhookURL,
						}.Build(),
						Filter: `this.spec.kind == NOTIFICATION_KIND_EVENT`,
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			sub := created.GetObject()

			sub.GetStatus().SetAutoPaused(true)
			_, err = server.Update(ctx, privatev1.NotificationSubscriptionsUpdateRequest_builder{
				Object:     sub,
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"status.auto_paused"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			// Mask-only unpause: id + spec.paused, no request spec body.
			_, err = server.Update(ctx, privatev1.NotificationSubscriptionsUpdateRequest_builder{
				Object:     privatev1.NotificationSubscription_builder{Id: sub.GetId()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.paused"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			got, err := server.Get(ctx, privatev1.NotificationSubscriptionsGetRequest_builder{
				Id: sub.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(got.GetObject().GetSpec().GetPaused()).To(BeFalse())
			Expect(got.GetObject().GetStatus().GetAutoPaused()).To(BeFalse())
		})
	})

})
