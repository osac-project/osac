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
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Notifications server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewNotificationsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if attribution logic is not set", func() {
			server, err := NewNotificationsServer().
				SetLogger(logger).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("attribution logic is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *NotificationsServer
		var privateServer *PrivateNotificationsServer
		const callerUser = "user-1"

		BeforeEach(func() {
			ctx = auth.ContextWithSubject(ctx, &auth.Subject{
				User:    callerUser,
				Tenants: collections.NewSet(testTenant),
			})

			var err error
			server, err = NewNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())

			privateServer, err = NewPrivateNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		tenantAdminContext := func() context.Context {
			return auth.ContextWithSubject(ctx, &auth.Subject{
				User:               callerUser,
				Tenants:            collections.NewSet(testTenant),
				TenantAdminTenants: []string{testTenant},
			})
		}
		platformAdminContext := func() context.Context {
			return auth.ContextWithSubject(ctx, &auth.Subject{
				User:    "platform-admin",
				Tenants: auth.AllTenants,
			})
		}

		inboxObject := func(recipient, eventID string) *privatev1.Notification {
			return privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "inbox-" + recipient + "-" + eventID}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        "osac.notification.event.resource_created",
					Source:      "osac-fulfillment",
					RecipientId: recipient,
					Title:       "Resource ready",
				}.Build(),
			}.Build()
		}

		inboxWithType := func(recipient, typeValue, eventID string) *privatev1.Notification {
			return privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{
					Name: "inbox-" + recipient + "-" + eventID,
				}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        typeValue,
					Source:      "osac-fulfillment",
					RecipientId: recipient,
					Title:       "Resource ready",
				}.Build(),
			}.Build()
		}

		createInbox := func(recipient, typeValue, eventID string) *privatev1.Notification {
			created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxWithType(recipient, typeValue, eventID),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return created.GetObject()
		}

		It("Creates a tenant announcement", func() {
			response, err := server.Create(tenantAdminContext(), publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "maint"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_WARNING,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    publicv1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "Maintenance",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			created := response.GetObject()
			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetKind()).To(Equal(
				publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT))
			Expect(created.GetSpec().GetScope()).To(Equal(
				publicv1.NotificationScope_NOTIFICATION_SCOPE_TENANT))
			Expect(created.GetMetadata().GetTenant()).To(Equal(testTenant))
		})

		It("Rejects tenant announcement Create for non-tenant-admins", func() {
			_, err := server.Create(ctx, publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "maint-user"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    publicv1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "Maintenance",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("Rejects tenant announcement Create for platform admins", func() {
			_, err := server.Create(platformAdminContext(), publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "maint-cpa"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    publicv1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "Maintenance",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("Allows platform admins to create platform announcements", func() {
			response, err := server.Create(platformAdminContext(), publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "platform-maint"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    publicv1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM,
						Title:    "Platform maintenance",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetObject().GetSpec().GetScope()).To(Equal(
				publicv1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM))
		})

		It("Rejects non-announcement public Create", func() {
			_, err := server.Create(ctx, publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "inbox"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_EVENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Title:    "Resource ready",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Rejects announcement Create without scope", func() {
			_, err := server.Create(ctx, publicv1.NotificationsCreateRequest_builder{
				Object: publicv1.Notification_builder{
					Metadata: publicv1.Metadata_builder{Name: "noscope"}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						Kind:     publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: publicv1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Title:    "x",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Uses standard List pagination limits", func() {
			const total = 5
			createdIDs := make([]string, 0, total)
			for i := range total {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject(callerUser, fmt.Sprintf("evt-page-%02d", i)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				createdIDs = append(createdIDs, created.GetObject().GetId())
			}

			all, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Limit: new(int32(1000)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(all.GetTotal()).To(BeNumerically(">=", int32(total)))
			listedIDs := make([]string, 0, len(all.GetItems()))
			for _, item := range all.GetItems() {
				listedIDs = append(listedIDs, item.GetId())
			}
			Expect(listedIDs).To(ContainElements(createdIDs))

			defaults, err := server.List(ctx, &publicv1.NotificationsListRequest{})
			Expect(err).ToNot(HaveOccurred())
			Expect(defaults.GetTotal()).To(Equal(all.GetTotal()))

			page, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Offset: new(int32(2)),
				Limit:  new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(page.GetTotal()).To(Equal(all.GetTotal()))
			Expect(page.GetSize()).To(Equal(int32(2)))
			Expect(page.GetItems()).To(HaveLen(2))
		})

		It("Lists newest notifications first with a deterministic page", func() {
			createdIDs := make([]string, 0, 3)
			for i := range 3 {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject(callerUser, fmt.Sprintf("evt-order-%02d", i)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				createdIDs = append(createdIDs, created.GetObject().GetId())
			}
			base := time.Date(2026, time.December, 1, 12, 0, 0, 0, time.UTC)
			for i, id := range createdIDs {
				tag, err := suiteTx.Exec(ctx,
					`update notifications set creation_timestamp = $1 where id = $2`,
					base.Add(time.Duration(i)*time.Minute), id)
				Expect(err).ToNot(HaveOccurred())
				Expect(tag.RowsAffected()).To(Equal(int64(1)))
			}

			firstPage, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Limit: new(int32(2)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(firstPage.GetTotal()).To(Equal(int32(3)))
			Expect(firstPage.GetItems()).To(HaveLen(2))
			Expect(firstPage.GetItems()[0].GetId()).To(Equal(createdIDs[2]))
			Expect(firstPage.GetItems()[1].GetId()).To(Equal(createdIDs[1]))

			secondPage, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Offset: new(int32(2)),
				Limit:  new(int32(2)),
				Order:  new("metadata.creation_timestamp asc"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(secondPage.GetItems()).To(HaveLen(1))
			Expect(secondPage.GetItems()[0].GetId()).To(Equal(createdIDs[2]))
		})

		It("Returns count-only when limit is explicitly 0", func() {
			_, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject(callerUser, "evt-count-only"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			list, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Limit: new(int32(0)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(list.GetTotal()).To(BeNumerically(">=", int32(1)))
			Expect(list.GetSize()).To(Equal(int32(0)))
			Expect(list.GetItems()).To(BeEmpty())
		})

		It("Hides other users' inbox rows from List/Get/Update/Delete", func() {
			other, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("other-user", "evt-other"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			otherID := other.GetObject().GetId()

			own, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject(callerUser, "evt-own"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			list, err := server.List(ctx, &publicv1.NotificationsListRequest{})
			Expect(err).ToNot(HaveOccurred())
			ids := make([]string, 0, len(list.GetItems()))
			for _, item := range list.GetItems() {
				ids = append(ids, item.GetId())
			}
			Expect(ids).To(ContainElement(own.GetObject().GetId()))
			Expect(ids).ToNot(ContainElement(otherID))

			_, err = server.Get(ctx, publicv1.NotificationsGetRequest_builder{Id: otherID}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			_, err = server.Update(ctx, publicv1.NotificationsUpdateRequest_builder{
				Object: publicv1.Notification_builder{
					Id: otherID,
					Metadata: publicv1.Metadata_builder{
						Version: other.GetObject().GetMetadata().GetVersion(),
					}.Build(),
					Spec: publicv1.NotificationSpec_builder{
						State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			_, err = server.Delete(ctx, publicv1.NotificationsDeleteRequest_builder{Id: otherID}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("Hides other users' inbox rows from platform admins", func() {
			other, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("other-user", "evt-admin-list"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			adminCtx := auth.ContextWithSubject(ctx, &auth.Subject{
				User:    "platform-admin",
				Tenants: auth.AllTenants,
			})
			list, err := server.List(adminCtx, publicv1.NotificationsListRequest_builder{
				Limit: new(int32(1000)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			ids := make([]string, 0, len(list.GetItems()))
			for _, item := range list.GetItems() {
				ids = append(ids, item.GetId())
			}
			Expect(ids).ToNot(ContainElement(other.GetObject().GetId()))

			_, err = server.Get(adminCtx, publicv1.NotificationsGetRequest_builder{
				Id: other.GetObject().GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("Rejects an invalid List filter", func() {
			_, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Filter: new(`true) || (true`),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Rejects an invalid List order", func() {
			_, err := server.List(ctx, publicv1.NotificationsListRequest_builder{
				Order: new("metadata.creation_timestamp sideways"),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		Describe("Bulk update", func() {
			stateOf := func(context context.Context, id string) publicv1.NotificationState {
				fetched, err := server.Get(context, publicv1.NotificationsGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				return fetched.GetObject().GetSpec().GetState()
			}

			// privateStateOf reads a row's state through the private API, for
			// rows the caller of the public API must not see.
			privateStateOf := func(id string) privatev1.NotificationState {
				fetched, err := privateServer.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				return fetched.GetObject().GetSpec().GetState()
			}

			bulkMarkRead := func(context context.Context, filter string) *publicv1.NotificationsUpdateResponse {
				updated, err := server.Update(context, publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(filter),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return updated
			}

			It("Marks only the caller's matching rows read and reports the count", func() {
				const matchingType = "osac.notification.event.resource_created"
				const otherType = "osac.notification.event.resource_ready"
				own := createInbox(callerUser, matchingType, "bulk-mine-a")
				ownOther := createInbox(callerUser, otherType, "bulk-mine-b")
				stranger := createInbox("other-user", matchingType, "bulk-stranger")

				updated := bulkMarkRead(ctx,
					fmt.Sprintf("this.spec.type == %q", matchingType))
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(updated.GetObject()).To(BeNil())
				Expect(stateOf(ctx, own.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_READ))
				Expect(stateOf(ctx, ownOther.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_UNREAD))
				Expect(privateStateOf(stranger.GetId())).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
			})

			It("Rejects an invalid filter", func() {
				_, err := server.Update(ctx, publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`true) || (true`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("invalid filter"))
			})

			It("Ignores lock in bulk mode", func() {
				created := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-lock")

				updated, err := server.Update(ctx, publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						// A version no row carries; a locked single-object
						// update would abort, bulk mode must not:
						Metadata: publicv1.Metadata_builder{Version: 987}.Build(),
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.state == 1`),
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(stateOf(ctx, created.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_READ))
			})

			It("Keeps rows outside the caller's visibility untouched", func() {
				createTenant("bulk-cross-tenant")
				visible := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-visible")
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "inbox-user-1-bulk-cross",
							Tenant: "bulk-cross-tenant",
						}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
							Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:        "osac.notification.event.resource_created",
							Source:      "osac-fulfillment",
							RecipientId: callerUser,
							Title:       "Resource ready",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				hidden := created.GetObject()

				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedVisibility, err := auth.NewVisibility().
					AddVisibleTenants(testTenant).
					Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(restrictedVisibility, nil).AnyTimes()
				restrictedServer, err := NewNotificationsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				updated, err := restrictedServer.Update(ctx, publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "` + callerUser + `"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(stateOf(ctx, visible.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_READ))
				Expect(stateOf(ctx, hidden.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_UNREAD))
			})

			It("Leaves master announcements untouched for tenant admins", func() {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{Name: "bulk-admin-master"}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
							Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:     "osac.notification.announcement.maintenance",
							Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
							Title:    "Maintenance",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				master := created.GetObject()
				own := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-admin-own")

				updated := bulkMarkRead(tenantAdminContext(), `true`)
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(stateOf(tenantAdminContext(), own.GetId())).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_READ))
				fetched, err := server.Get(tenantAdminContext(), publicv1.NotificationsGetRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(fetched.GetObject().GetSpec().GetState()).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED))
			})

			It("Keeps the single-object update returning the object without a count", func() {
				created := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-single")

				updated, err := server.Update(ctx, publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						Id: created.GetId(),
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetId()).To(Equal(created.GetId()))
				Expect(updated.GetCount()).To(Equal(int32(0)))
			})
		})

		Describe("Bulk delete", func() {
			exists := func(context context.Context, id string) bool {
				_, err := server.Get(context, publicv1.NotificationsGetRequest_builder{Id: id}.Build())
				return err == nil
			}

			// privateExists reads through the private API, for rows the caller
			// of the public API must not see.
			privateExists := func(id string) bool {
				_, err := privateServer.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
				return err == nil
			}

			bulkDismiss := func(context context.Context, filter string) *publicv1.NotificationsDeleteResponse {
				deleted, err := server.Delete(context, publicv1.NotificationsDeleteRequest_builder{
					Filter: new(filter),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return deleted
			}

			It("Dismisses only the caller's matching rows and reports the count", func() {
				const matchingType = "osac.notification.event.resource_created"
				const otherType = "osac.notification.event.resource_ready"
				own := createInbox(callerUser, matchingType, "bulk-del-mine-a")
				ownOther := createInbox(callerUser, otherType, "bulk-del-mine-b")
				stranger := createInbox("other-user", matchingType, "bulk-del-stranger")

				deleted := bulkDismiss(ctx, fmt.Sprintf("this.spec.type == %q", matchingType))
				Expect(deleted.GetCount()).To(Equal(int32(1)))
				Expect(exists(ctx, own.GetId())).To(BeFalse())
				Expect(exists(ctx, ownOther.GetId())).To(BeTrue())
				Expect(privateExists(stranger.GetId())).To(BeTrue())

				// The dismissed row is archived the way a one-by-one dismissal
				// is; the rows left alone are not archived at all:
				archived := func(id string) int {
					var count int
					Expect(suiteTx.QueryRow(ctx,
						`select count(*) from archived_notifications where id = $1`, id).
						Scan(&count)).To(Succeed())
					return count
				}
				Expect(archived(own.GetId())).To(Equal(1))
				Expect(archived(ownOther.GetId())).To(BeZero())
				Expect(archived(stranger.GetId())).To(BeZero())
			})

			It("Rejects an invalid filter", func() {
				_, err := server.Delete(ctx, publicv1.NotificationsDeleteRequest_builder{
					Filter: new(`true) || (true`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("invalid filter"))
			})

			It("Keeps rows outside the caller's visibility untouched", func() {
				createTenant("bulk-del-cross-tenant")
				visible := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-del-visible")
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "inbox-user-1-bulk-del-cross",
							Tenant: "bulk-del-cross-tenant",
						}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
							Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:        "osac.notification.event.resource_created",
							Source:      "osac-fulfillment",
							RecipientId: callerUser,
							Title:       "Resource ready",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				hidden := created.GetObject()

				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedVisibility, err := auth.NewVisibility().
					AddVisibleTenants(testTenant).
					Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(restrictedVisibility, nil).AnyTimes()
				restrictedServer, err := NewNotificationsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				deleted, err := restrictedServer.Delete(ctx, publicv1.NotificationsDeleteRequest_builder{
					Filter: new(`this.spec.recipient_id == "` + callerUser + `"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(deleted.GetCount()).To(Equal(int32(1)))
				Expect(privateExists(visible.GetId())).To(BeFalse())
				Expect(privateExists(hidden.GetId())).To(BeTrue())
			})

			It("Leaves master announcements untouched for tenant admins", func() {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{Name: "bulk-del-admin-master"}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
							Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:     "osac.notification.announcement.maintenance",
							Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
							Title:    "Maintenance",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				master := created.GetObject()
				own := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-del-admin-own")

				deleted := bulkDismiss(tenantAdminContext(), `true`)
				Expect(deleted.GetCount()).To(Equal(int32(1)))
				Expect(exists(tenantAdminContext(), own.GetId())).To(BeFalse())
				Expect(exists(tenantAdminContext(), master.GetId())).To(BeTrue())
			})

			It("Keeps the single-object delete returning an empty response", func() {
				created := createInbox(callerUser, "osac.notification.event.resource_created", "bulk-del-single")

				deleted, err := server.Delete(ctx, publicv1.NotificationsDeleteRequest_builder{
					Id: created.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(deleted.GetCount()).To(Equal(int32(0)))
				Expect(exists(ctx, created.GetId())).To(BeFalse())
			})
		})

		It("Rejects announcement Delete for tenant users", func() {
			created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: privatev1.Notification_builder{
					Metadata: privatev1.Metadata_builder{Name: "no-user-del"}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "Admin only delete",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(ctx, publicv1.NotificationsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("Allows tenant admins to delete tenant announcements", func() {
			created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: privatev1.Notification_builder{
					Metadata: privatev1.Metadata_builder{Name: "ann-tenant-admin-del"}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "tenant admin delete",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(tenantAdminContext(), publicv1.NotificationsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		It("Rejects platform admin Delete of tenant announcements", func() {
			created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: privatev1.Notification_builder{
					Metadata: privatev1.Metadata_builder{Name: "ann-cpa-tenant-del"}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "platform admin tenant delete",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(platformAdminContext(), publicv1.NotificationsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("Allows platform admin Delete of platform announcements", func() {
			created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: privatev1.Notification_builder{
					Metadata: privatev1.Metadata_builder{Name: "ann-admin-del"}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM,
						Title:    "admin delete",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = server.Delete(platformAdminContext(), publicv1.NotificationsDeleteRequest_builder{
				Id: created.GetObject().GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
		})

		Describe("Announcement copies", func() {
			insertUser := func(id, username, tenant string) {
				_, err := suiteTx.Exec(ctx,
					`insert into users (id, name, tenant, data)
					values ($1, $1, $2, jsonb_build_object('spec',
					jsonb_build_object('username', $3::text)))`,
					id, tenant, username)
				Expect(err).ToNot(HaveOccurred())
			}

			// insertTenant seeds the tenants row another tenant's objects need.
			insertTenant := func(name string) {
				_, err := suiteTx.Exec(ctx,
					`insert into tenants (id, name, tenant, creator, data)
					values ($1, $1, $1, 'system', '{}')`, name)
				Expect(err).ToNot(HaveOccurred())
			}

			userContext := func(username string) context.Context {
				return auth.ContextWithSubject(ctx, &auth.Subject{
					User:    username,
					Tenants: collections.NewSet(testTenant),
				})
			}

			announcement := func(scope privatev1.NotificationScope, name string) *privatev1.Notification {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{Name: name}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
							Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:     "osac.notification.announcement.maintenance",
							Scope:    scope,
							Title:    "Maintenance",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			// adminContextOf builds a caller who administers the given tenants
			// and, when memberOf names more, is a plain member of those.
			adminContextOf := func(adminTenants, memberTenants []string) context.Context {
				tenants := append(slices.Clone(adminTenants), memberTenants...)
				return auth.ContextWithSubject(ctx, &auth.Subject{
					User:               callerUser,
					Tenants:            collections.NewSet(tenants...),
					TenantAdminTenants: adminTenants,
				})
			}

			// announcementIn stores a tenant announcement in the given tenant,
			// the way a tenant admin of that tenant would.
			announcementIn := func(tenant, name string) *privatev1.Notification {
				created, err := privateServer.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
							Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:     "osac.notification.announcement.maintenance",
							Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
							Title:    "Maintenance",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return created.GetObject()
			}

			copyIDFor := func(masterID, username string) string {
				rows, err := suiteTx.Query(ctx, `
					select id from notifications
					where deletion_timestamp = 'epoch'
					  and data -> 'spec' -> 'source_announcement' ->> 'id' = $1
					  and data -> 'spec' ->> 'recipient_id' = $2`, masterID, username)
				Expect(err).ToNot(HaveOccurred())
				defer rows.Close()
				var id string
				for rows.Next() {
					Expect(rows.Scan(&id)).To(Succeed())
				}
				Expect(rows.Err()).To(Succeed())
				Expect(id).ToNot(BeEmpty())
				return id
			}

			listIDs := func(listCtx context.Context) []string {
				list, err := server.List(listCtx, publicv1.NotificationsListRequest_builder{
					Limit: new(int32(1000)),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				ids := make([]string, 0, len(list.GetItems()))
				for _, item := range list.GetItems() {
					ids = append(ids, item.GetId())
				}
				return ids
			}

			listIDsAs := func(username string) []string {
				return listIDs(userContext(username))
			}

			It("Shows each user only their own copy, never the master or another user's copy", func() {
				insertUser("vis-user-a", "alice", testTenant)
				insertUser("vis-user-b", "bob", testTenant)
				master := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "vis-announcement")

				aliceCopy := copyIDFor(master.GetId(), "alice")
				bobCopy := copyIDFor(master.GetId(), "bob")

				// The master stores no recipient_id key at all, so its absence
				// must read as the empty string for any clause to match it.
				aliceIDs := listIDsAs("alice")
				Expect(aliceIDs).To(ContainElement(aliceCopy))
				Expect(aliceIDs).ToNot(ContainElement(bobCopy))
				Expect(aliceIDs).ToNot(ContainElement(master.GetId()))
				bobIDs := listIDsAs("bob")
				Expect(bobIDs).To(ContainElement(bobCopy))
				Expect(bobIDs).ToNot(ContainElement(aliceCopy))
				Expect(bobIDs).ToNot(ContainElement(master.GetId()))
			})

			It("Lists each admin only the masters of the scope it manages", func() {
				insertUser("masters-user-a", "alice", testTenant)
				tenantMaster := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "masters-tenant")
				platformMaster := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "masters-platform")
				aliceCopy := copyIDFor(tenantMaster.GetId(), "alice")

				// A tenant admin lists the tenant masters and nothing else:
				adminIDs := listIDs(tenantAdminContext())
				Expect(adminIDs).To(ContainElement(tenantMaster.GetId()))
				Expect(adminIDs).ToNot(ContainElement(platformMaster.GetId()))
				Expect(adminIDs).ToNot(ContainElement(aliceCopy))

				// A platform admin lists the platform masters and nothing else:
				platformIDs := listIDs(platformAdminContext())
				Expect(platformIDs).To(ContainElement(platformMaster.GetId()))
				Expect(platformIDs).ToNot(ContainElement(tenantMaster.GetId()))

				// A regular user's list keeps every master out:
				userIDs := listIDsAs("alice")
				Expect(userIDs).To(ContainElement(aliceCopy))
				Expect(userIDs).ToNot(ContainElement(tenantMaster.GetId()))
				Expect(userIDs).ToNot(ContainElement(platformMaster.GetId()))

				// Get-by-id follows the same scope rules:
				_, err := server.Get(tenantAdminContext(), publicv1.NotificationsGetRequest_builder{
					Id: platformMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
				_, err = server.Get(platformAdminContext(), publicv1.NotificationsGetRequest_builder{
					Id: tenantMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
				_, err = server.Get(userContext("alice"), publicv1.NotificationsGetRequest_builder{
					Id: tenantMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("Agrees between Get and List on who may read a master", func() {
				insertUser("agree-user-a", "alice", testTenant)
				insertTenant("agree-other-tenant")
				tenantMaster := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "agree-tenant")
				otherMaster := announcementIn("agree-other-tenant", "agree-other")
				platformMaster := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "agree-platform")

				adminCtx := adminContextOf([]string{testTenant}, []string{"agree-other-tenant"})
				// List agrees with Get: the admin of testTenant who is only a
				// member of the other tenant lists their own tenant's master,
				// never the other tenant's and never the platform master:
				adminIDs := listIDs(adminCtx)
				Expect(adminIDs).To(ContainElement(tenantMaster.GetId()))
				Expect(adminIDs).ToNot(ContainElement(otherMaster.GetId()))
				Expect(adminIDs).ToNot(ContainElement(platformMaster.GetId()))
				_, err := server.Get(adminCtx, publicv1.NotificationsGetRequest_builder{
					Id: tenantMaster.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				_, err = server.Get(adminCtx, publicv1.NotificationsGetRequest_builder{
					Id: otherMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
				_, err = server.Get(adminCtx, publicv1.NotificationsGetRequest_builder{
					Id: platformMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))

				// A regular user reads no master at all:
				_, err = server.Get(userContext("alice"), publicv1.NotificationsGetRequest_builder{
					Id: tenantMaster.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))

				// A platform admin reads every master:
				_, err = server.Get(platformAdminContext(), publicv1.NotificationsGetRequest_builder{
					Id: platformMaster.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Lets a recipient mark their copy read and dismiss it", func() {
				insertUser("state-user-a", "alice", testTenant)
				master := announcement(privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "state-announcement")
				aliceCopy := copyIDFor(master.GetId(), "alice")

				fetched, err := server.Get(userContext("alice"), publicv1.NotificationsGetRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated, err := server.Update(userContext("alice"), publicv1.NotificationsUpdateRequest_builder{
					Object: publicv1.Notification_builder{
						Id: aliceCopy,
						Metadata: publicv1.Metadata_builder{
							Version: fetched.GetObject().GetMetadata().GetVersion(),
						}.Build(),
						Spec: publicv1.NotificationSpec_builder{
							State: publicv1.NotificationState_NOTIFICATION_STATE_READ,
						}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetObject().GetSpec().GetState()).To(Equal(
					publicv1.NotificationState_NOTIFICATION_STATE_READ))

				_, err = server.Delete(userContext("alice"), publicv1.NotificationsDeleteRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				// The master survives its copy's dismissal and stays admin-gated:
				_, err = server.Get(userContext("alice"), publicv1.NotificationsGetRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("Keeps another user's copy hidden from Get", func() {
				insertUser("hidden-user-a", "alice", testTenant)
				insertUser("hidden-user-b", "bob", testTenant)
				master := announcement(privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "hidden-announcement")
				aliceCopy := copyIDFor(master.GetId(), "alice")

				_, err := server.Get(userContext("bob"), publicv1.NotificationsGetRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("Keeps another user's copy hidden from Delete", func() {
				insertUser("del-user-a", "alice", testTenant)
				insertUser("del-user-b", "bob", testTenant)
				master := announcement(privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "del-announcement")
				aliceCopy := copyIDFor(master.GetId(), "alice")

				_, err := server.Delete(userContext("bob"), publicv1.NotificationsDeleteRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))

				// The owner keeps their row:
				_, err = server.Get(userContext("alice"), publicv1.NotificationsGetRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
			})

			It("Lets a recipient dismiss their own platform-scope copy", func() {
				insertUser("platform-del-user", "alice", testTenant)
				master := announcement(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "platform-del-announcement")
				aliceCopy := copyIDFor(master.GetId(), "alice")

				_, err := server.Delete(userContext("alice"), publicv1.NotificationsDeleteRequest_builder{
					Id: aliceCopy,
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				// The master survives its copy's dismissal and stays admin-gated:
				_, err = server.Delete(userContext("alice"), publicv1.NotificationsDeleteRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			})
		})
	})
})
