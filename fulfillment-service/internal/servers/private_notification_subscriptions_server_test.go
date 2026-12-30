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

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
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

	Describe("Notifications client status writes", func() {
		const clientID = "osac-notifications"
		const issuer = "https://keycloak.example/realms/osac"
		const retargetedWebhookURL = "https://9.9.9.9/osac-hooks/retargeted"

		var (
			tenantServer     *PrivateNotificationSubscriptionsServer
			writer           *PrivateNotificationSubscriptionsServer
			evaluator        *auth.RoleEvaluator
			interceptor      *auth.GrpcAuthzInterceptor
			notificationsCtx context.Context
			stored           *privatev1.NotificationSubscription
			update           func(callerCtx context.Context, object *privatev1.NotificationSubscription,
				paths ...string) (*privatev1.NotificationSubscription, error)
		)

		BeforeEach(func() {
			secretsMock := &mockPrivateSecretsServer{
				createFunc: func(_ context.Context, req *privatev1.SecretsCreateRequest) (
					*privatev1.SecretsCreateResponse, error) {
					obj := req.GetObject()
					obj.SetId("sec-status-writes")
					if obj.GetMetadata() == nil {
						obj.SetMetadata(&privatev1.Metadata{})
					}
					if obj.GetMetadata().GetName() == "" {
						obj.GetMetadata().SetName("whsec-status-writes")
					}
					return privatev1.SecretsCreateResponse_builder{Object: obj}.Build(), nil
				},
			}
			var err error
			// The tenant-facing server creates the fixture subscription and
			// serves the same-issuer caller that is not the notifications
			// client; the mock tenancy stands in for the suite user's scope.
			tenantServer, err = NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				SetSecretsServer(secretsMock).
				SetNotificationsIssuer(issuer).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// The evaluator assigns the dedicated status-writer Role on Update,
			// so the client passes authz for the whole method; the server's
			// deny-list is what holds the write to the two status paths.
			evaluator, err = auth.NewEvaluator().SetNotificationsIssuer(issuer).Build()
			Expect(err).ToNot(HaveOccurred())
			interceptor, err = auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
			Expect(err).ToNot(HaveOccurred())
			// The worker is platform-scoped, so its status writes cross tenants
			// through the real tenancy logic, like the signing-secret reader.
			writeTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			writer, err = NewPrivateNotificationSubscriptionsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(writeTenancy).
				SetSecretsServer(secretsMock).
				SetNotificationsIssuer(issuer).
				Build()
			Expect(err).ToNot(HaveOccurred())

			created, err := tenantServer.Create(ctx, privatev1.NotificationSubscriptionsCreateRequest_builder{
				Object: privatev1.NotificationSubscription_builder{
					Metadata: privatev1.Metadata_builder{Name: "whsub-status-writes"}.Build(),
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
			stored = created.GetObject()

			// The worker's verified client identity: deployment issuer,
			// service-account client claims, and the API audience.
			notificationsCtx = auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
				"iss":                issuer,
				"azp":                clientID,
				"client_id":          clientID,
				"aud":                auth.Audience,
				"preferred_username": "service-account-" + clientID,
				"realm_access":       map[string]any{"roles": []any{clientID}},
			}})

			update = func(callerCtx context.Context, object *privatev1.NotificationSubscription,
				paths ...string) (*privatev1.NotificationSubscription, error) {
				identity, err := auth.ExtractAuthContext(auth.TokenFromContext(callerCtx))
				Expect(err).ToNot(HaveOccurred())
				subject, err := evaluator.ResolveSubject(callerCtx, identity,
					privatev1.NotificationSubscriptions_Update_FullMethodName)
				Expect(err).ToNot(HaveOccurred())
				callerCtx = auth.ContextWithSubject(callerCtx, subject)
				request := privatev1.NotificationSubscriptionsUpdateRequest_builder{
					Object:     object,
					UpdateMask: &fieldmaskpb.FieldMask{Paths: paths},
				}.Build()
				response, err := interceptor.UnaryServer(callerCtx, request,
					&grpc.UnaryServerInfo{FullMethod: privatev1.NotificationSubscriptions_Update_FullMethodName},
					func(ctx context.Context, _ any) (any, error) { return writer.Update(ctx, request) })
				if err != nil {
					return nil, err
				}
				return response.(*privatev1.NotificationSubscriptionsUpdateResponse).GetObject(), nil
			}
		})

		It("lets the client update the two status paths", func() {
			// The worker's auto-pause write carries both status paths.
			secretID := stored.GetStatus().GetSigningSecret().GetId()
			stored.GetStatus().SetAutoPaused(true)
			stored.GetStatus().SetLastDeliveryStatus("failed")
			paused, err := update(notificationsCtx, stored, "status.auto_paused", "status.last_delivery_status")
			Expect(err).ToNot(HaveOccurred())
			Expect(paused.GetStatus().GetAutoPaused()).To(BeTrue())
			Expect(paused.GetStatus().GetLastDeliveryStatus()).To(Equal("failed"))
			// A status write must not disturb the signing secret.
			Expect(paused.GetStatus().GetSigningSecret().GetId()).To(Equal(secretID))

			// The worker's per-delivery write touches last_delivery_status alone.
			paused.GetStatus().SetLastDeliveryStatus("delivered")
			delivered, err := update(notificationsCtx, paused, "status.last_delivery_status")
			Expect(err).ToNot(HaveOccurred())
			Expect(delivered.GetStatus().GetLastDeliveryStatus()).To(Equal("delivered"))
			Expect(delivered.GetStatus().GetAutoPaused()).To(BeTrue())
		})

		It("denies every spec path with the path named", func() {
			// Each request carries a valid, changed spec, so it clears
			// validateUpdatePaths and the denial comes from the deny-list.
			candidate := func() *privatev1.NotificationSubscription {
				return privatev1.NotificationSubscription_builder{
					Id: stored.GetId(),
					Spec: privatev1.NotificationSubscriptionSpec_builder{
						Channel: privatev1.NotificationSubscriptionChannel_builder{
							Type:   privatev1.NotificationSubscriptionChannelType_NOTIFICATION_SUBSCRIPTION_CHANNEL_TYPE_WEBHOOK,
							Target: retargetedWebhookURL,
						}.Build(),
						Filter: `this.spec.severity == NOTIFICATION_SEVERITY_CRITICAL`,
						Paused: true,
					}.Build(),
				}.Build()
			}
			for _, path := range []string{
				"spec.channel",
				"spec.channel.type",
				"spec.channel.target",
				"spec.filter",
				"spec.paused",
			} {
				_, err := update(notificationsCtx, candidate(), path)
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied), "path %s", path)
				Expect(err).To(MatchError(ContainSubstring(
					fmt.Sprintf("path %q is denied", path))), "path %s", path)
			}

			// A spec path smuggled in next to a status path is still denied.
			smuggled := candidate()
			smuggled.SetStatus(privatev1.NotificationSubscriptionStatus_builder{AutoPaused: false}.Build())
			_, err := update(notificationsCtx, smuggled, "status.auto_paused", "spec.paused")
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			Expect(err).To(MatchError(ContainSubstring(`path "spec.paused" is denied`)))
		})

		It("does not narrow other clients from the deployment issuer", func() {
			// Same issuer, different client: the deny-list must not fire, and
			// the tenant keeps its spec.paused write.
			otherClientCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
				"iss":                issuer,
				"azp":                "tenant-webhook-manager",
				"client_id":          "tenant-webhook-manager",
				"aud":                auth.Audience,
				"preferred_username": "service-account-tenant-webhook-manager",
			}})
			_, err := tenantServer.Update(otherClientCtx, privatev1.NotificationSubscriptionsUpdateRequest_builder{
				Object:     privatev1.NotificationSubscription_builder{Id: stored.GetId()}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.paused"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})
	})

})
