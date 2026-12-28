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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Private notifications server", func() {
	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			server, err := NewPrivateNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(server).ToNot(BeNil())
		})

		It("Fails if logger is not set", func() {
			server, err := NewPrivateNotificationsServer().
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).To(MatchError("logger is mandatory"))
			Expect(server).To(BeNil())
		})

		It("Fails if tenancy logic is not set", func() {
			server, err := NewPrivateNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				Build()
			Expect(err).To(MatchError("tenancy logic is mandatory"))
			Expect(server).To(BeNil())
		})
	})

	Describe("Behaviour", func() {
		var server *PrivateNotificationsServer

		BeforeEach(func() {
			var err error
			server, err = NewPrivateNotificationsServer().
				SetLogger(logger).
				SetAttributionLogic(attribution).
				SetTenancyLogic(tenancy).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		inboxObjectForKind := func(kind privatev1.NotificationKind, typeValue, recipient, eventID string) *privatev1.Notification {
			return privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{
					Name: "inbox-" + recipient + "-" + eventID,
				}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        kind,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        typeValue,
					Source:      "osac-fulfillment",
					RecipientId: recipient,
					Title:       "Resource ready",
				}.Build(),
			}.Build()
		}

		inboxObject := func(recipient, eventID string) *privatev1.Notification {
			return inboxObjectForKind(
				privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
				"osac.notification.event.resource_created",
				recipient,
				eventID,
			)
		}

		announcementObject := func(scope privatev1.NotificationScope, name string) *privatev1.Notification {
			return privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: name}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Scope:    scope,
					Title:    "Maintenance",
				}.Build(),
			}.Build()
		}

		It("Creates an inbox notification with default unread state", func() {
			response, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("user-1", "evt-1"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			created := response.GetObject()
			Expect(created.GetId()).ToNot(BeEmpty())
			Expect(created.GetSpec().GetState()).To(Equal(
				privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
			Expect(created.GetMetadata().GetTenant()).To(Equal(testTenant))
		})

		It("Deletes an inbox notification and returns an empty response", func() {
			created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("user-1", "delete-empty-response"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			createdID := created.GetObject().GetId()

			response, err := server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
				Id: createdID,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response).ToNot(BeNil())
			Expect(proto.Equal(response, &privatev1.NotificationsDeleteResponse{})).To(BeTrue())

			_, err = server.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: createdID}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			// The single-object delete archives the row; the bulk delete must match it:
			var archived int
			Expect(suiteTx.QueryRow(ctx,
				`select count(*) from archived_notifications where id = $1`, createdID).
				Scan(&archived)).To(Succeed())
			Expect(archived).To(Equal(1))
		})

		DescribeTable("Creates inbox notifications for every event-driven kind",
			func(kind privatev1.NotificationKind, typeValue string) {
				response, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObjectForKind(kind, typeValue, "user-1", "evt-kind"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(response.GetObject().GetSpec().GetKind()).To(Equal(kind))
			},
			Entry("event", privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
				"osac.notification.event.resource_created"),
			Entry("quota", privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA,
				"osac.notification.quota.warning"),
			Entry("billing", privatev1.NotificationKind_NOTIFICATION_KIND_BILLING,
				"osac.notification.billing.low_balance"),
		)

		It("Rejects a type segment that does not match the kind", func() {
			_, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObjectForKind(
					privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA,
					"osac.notification.event.resource_created",
					"user-1",
					"evt-mismatch",
				),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Updates only spec.state on inbox items", func() {
			created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("user-1", "evt-2"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
				Object: privatev1.Notification_builder{
					Id: created.GetObject().GetId(),
					Metadata: privatev1.Metadata_builder{
						Version: created.GetObject().GetMetadata().GetVersion(),
					}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						State: privatev1.NotificationState_NOTIFICATION_STATE_READ,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetState()).To(Equal(
				privatev1.NotificationState_NOTIFICATION_STATE_READ))

			_, err = server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
				Object: privatev1.Notification_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.NotificationSpec_builder{
						Title: "nope",
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Keeps the single-object update returning the object without a count", func() {
			created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: inboxObject("user-1", "evt-single-count"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
				Object: privatev1.Notification_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.NotificationSpec_builder{
						State: privatev1.NotificationState_NOTIFICATION_STATE_READ,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(updated.GetObject().GetSpec().GetState()).To(Equal(
				privatev1.NotificationState_NOTIFICATION_STATE_READ))
			Expect(updated.GetCount()).To(Equal(int32(0)))
		})

		Describe("Bulk update", func() {
			stateOf := func(id string) privatev1.NotificationState {
				fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
				Expect(err).ToNot(HaveOccurred())
				return fetched.GetObject().GetSpec().GetState()
			}

			readState := privatev1.NotificationSpec_builder{
				State: privatev1.NotificationState_NOTIFICATION_STATE_READ,
			}

			It("Marks every matching notification read and reports the count", func() {
				ownIDs := make([]string, 0, 3)
				for _, eventID := range []string{"bulk-a", "bulk-b", "bulk-c"} {
					created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
						Object: inboxObject("user-1", eventID),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					ownIDs = append(ownIDs, created.GetObject().GetId())
				}
				other, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-2", "bulk-other"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(3)))
				Expect(updated.GetObject()).To(BeNil())

				for _, id := range ownIDs {
					Expect(stateOf(id)).To(Equal(privatev1.NotificationState_NOTIFICATION_STATE_READ))
				}
				Expect(stateOf(other.GetObject().GetId())).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
			})

			It("Reports zero when nothing matches", func() {
				_, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-zero"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "nobody"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(0)))
			})

			It("Ignores lock in bulk mode", func() {
				created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-lock"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						// A version no row carries; a locked single-object
						// update would abort, bulk mode must not:
						Metadata: privatev1.Metadata_builder{Version: 987}.Build(),
						Spec:     readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "user-1"`),
					Lock:       true,
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(stateOf(created.GetObject().GetId())).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_READ))
			})

			It("Leaves master announcements untouched", func() {
				master, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "bulk-master"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				updated, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`true`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(0)))

				fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{
					Id: master.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(fetched.GetObject().GetSpec().GetState()).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED))
			})

			It("Rejects an invalid filter", func() {
				_, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`true) || (true`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("Requires the update mask", func() {
				_, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					Filter: new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("Rejects a mask outside spec.state", func() {
				_, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: privatev1.NotificationSpec_builder{Title: "nope"}.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
					Filter:     new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("field 'spec.title' is immutable"))
			})

			It("Rejects a request without a state", func() {
				_, err := server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object:     &privatev1.Notification{},
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(ContainSubstring("field 'spec.state' is required"))
			})

			It("Keeps rows outside the caller's visibility untouched", func() {
				createTenant("bulk-other-tenant")
				visible, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-visible"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				hidden, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "inbox-user-1-bulk-hidden",
							Tenant: "bulk-other-tenant",
						}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
							Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:        "osac.notification.event.resource_created",
							Source:      "osac-fulfillment",
							RecipientId: "user-1",
							Title:       "Resource ready",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedVisibility, err := auth.NewVisibility().
					AddVisibleTenants(testTenant).
					Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(restrictedVisibility, nil).AnyTimes()
				restrictedServer, err := NewPrivateNotificationsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				updated, err := restrictedServer.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
					Object: privatev1.Notification_builder{
						Spec: readState.Build(),
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
					Filter:     new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(updated.GetCount()).To(Equal(int32(1)))
				Expect(stateOf(visible.GetObject().GetId())).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_READ))
				Expect(stateOf(hidden.GetObject().GetId())).To(Equal(
					privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
			})
		})

		Describe("Bulk delete", func() {
			exists := func(id string) bool {
				_, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
				return err == nil
			}

			// archivedCount returns how many archived rows carry the id, the
			// way the single-object delete tests assert archiving.
			archivedCount := func(id string) int {
				var count int
				Expect(suiteTx.QueryRow(ctx,
					`select count(*) from archived_notifications where id = $1`, id).
					Scan(&count)).To(Succeed())
				return count
			}

			bulkDelete := func(filter string) *privatev1.NotificationsDeleteResponse {
				deleted, err := server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Filter: new(filter),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return deleted
			}

			It("Deletes every matching notification and reports the count", func() {
				ownIDs := make([]string, 0, 3)
				for _, eventID := range []string{"bulk-del-a", "bulk-del-b", "bulk-del-c"} {
					created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
						Object: inboxObject("user-1", eventID),
					}.Build())
					Expect(err).ToNot(HaveOccurred())
					ownIDs = append(ownIDs, created.GetObject().GetId())
				}
				other, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-2", "bulk-del-other"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				deleted := bulkDelete(`this.spec.recipient_id == "user-1"`)
				Expect(deleted.GetCount()).To(Equal(int32(3)))

				for _, id := range ownIDs {
					Expect(exists(id)).To(BeFalse())
					// Each dismissed row is archived, the way a one-by-one
					// dismissal archives it:
					Expect(archivedCount(id)).To(Equal(1))
				}
				// The archived copy carries the dismissal time, like the
				// single-object delete's archived copy:
				var deletionSet bool
				Expect(suiteTx.QueryRow(ctx,
					`select deletion_timestamp <> 'epoch' from archived_notifications where id = $1`,
					ownIDs[0]).Scan(&deletionSet)).To(Succeed())
				Expect(deletionSet).To(BeTrue())
				Expect(exists(other.GetObject().GetId())).To(BeTrue())
				// A row the filter does not match is neither deleted nor archived:
				Expect(archivedCount(other.GetObject().GetId())).To(BeZero())
			})

			It("Leaves finalizer-protected rows in place", func() {
				created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-del-finalizer"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				id := created.GetObject().GetId()
				_, err = suiteTx.Exec(ctx,
					`update notifications set finalizers = '{osac.example/protect}' where id = $1`, id)
				Expect(err).ToNot(HaveOccurred())

				// A row with finalizers is not removable — the single-object
				// delete leaves it in place, deleting — so the bulk delete
				// skips it instead of stranding it outside the archive:
				deleted := bulkDelete(`this.spec.recipient_id == "user-1"`)
				Expect(deleted.GetCount()).To(Equal(int32(0)))
				Expect(exists(id)).To(BeTrue())
				Expect(archivedCount(id)).To(BeZero())
			})

			It("Reports zero when nothing matches", func() {
				created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-del-zero"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				deleted := bulkDelete(`this.spec.recipient_id == "nobody"`)
				Expect(deleted.GetCount()).To(Equal(int32(0)))
				Expect(exists(created.GetObject().GetId())).To(BeTrue())
			})

			It("Rejects an invalid filter", func() {
				_, err := server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Filter: new(`true) || (true`),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			})

			It("Leaves master announcements untouched", func() {
				master, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "bulk-del-master"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				deleted := bulkDelete(`true`)
				Expect(deleted.GetCount()).To(Equal(int32(0)))
				Expect(exists(master.GetObject().GetId())).To(BeTrue())
			})

			It("Keeps master copies alive until the master itself is deleted", func() {
				_, err := suiteTx.Exec(ctx,
					`insert into users (id, name, tenant, data)
					values ($1, $1, $2, jsonb_build_object('spec',
					jsonb_build_object('username', $3::text)))`,
					"bulk-del-user-a", testTenant, "alice")
				Expect(err).ToNot(HaveOccurred())
				master, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "bulk-del-master-copy"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				copyCount := func() int {
					var count int
					Expect(suiteTx.QueryRow(ctx, `
						select count(*) from notifications
						where deletion_timestamp = 'epoch'
						  and data -> 'spec' -> 'source_announcement' ->> 'id' = $1`,
						master.GetObject().GetId()).Scan(&count)).To(Succeed())
					return count
				}
				Expect(copyCount()).To(Equal(1))

				// The filter matches masters only, and the master-exclusion
				// clause must keep the master — and with it the copy — alive:
				deleted := bulkDelete(`this.spec.recipient_id == ""`)
				Expect(deleted.GetCount()).To(Equal(int32(0)))
				Expect(exists(master.GetObject().GetId())).To(BeTrue())
				Expect(copyCount()).To(Equal(1))

				// Only deleting the master removes the copy:
				_, err = server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Id: master.GetObject().GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(copyCount()).To(Equal(0))
			})

			It("Keeps rows outside the caller's visibility untouched", func() {
				createTenant("bulk-del-other-tenant")
				visible, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: inboxObject("user-1", "bulk-del-visible"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				hidden, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{
							Name:   "inbox-user-1-bulk-del-hidden",
							Tenant: "bulk-del-other-tenant",
						}.Build(),
						Spec: privatev1.NotificationSpec_builder{
							Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
							Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
							Type:        "osac.notification.event.resource_created",
							Source:      "osac-fulfillment",
							RecipientId: "user-1",
							Title:       "Resource ready",
						}.Build(),
					}.Build(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
				restrictedVisibility, err := auth.NewVisibility().
					AddVisibleTenants(testTenant).
					Build()
				Expect(err).ToNot(HaveOccurred())
				restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
					Return(restrictedVisibility, nil).AnyTimes()
				restrictedServer, err := NewPrivateNotificationsServer().
					SetLogger(logger).
					SetAttributionLogic(attribution).
					SetTenancyLogic(restrictedTenancy).
					Build()
				Expect(err).ToNot(HaveOccurred())

				deleted, err := restrictedServer.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Filter: new(`this.spec.recipient_id == "user-1"`),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(deleted.GetCount()).To(Equal(int32(1)))
				Expect(exists(visible.GetObject().GetId())).To(BeFalse())
				Expect(exists(hidden.GetObject().GetId())).To(BeTrue())
			})
		})

		It("Creates tenant announcements and rejects announcement updates", func() {
			created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: announcementObject(
					privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, "maint"),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(created.GetObject().GetSpec().GetKind()).To(Equal(
				privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT))

			_, err = server.Update(ctx, privatev1.NotificationsUpdateRequest_builder{
				Object: privatev1.Notification_builder{
					Id: created.GetObject().GetId(),
					Spec: privatev1.NotificationSpec_builder{
						State: privatev1.NotificationState_NOTIFICATION_STATE_READ,
					}.Build(),
				}.Build(),
				UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.state"}},
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		})

		It("Forces shared tenant for platform announcements", func() {
			created, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
				Object: privatev1.Notification_builder{
					Metadata: privatev1.Metadata_builder{
						Name:   "platform-maint",
						Tenant: testTenant,
					}.Build(),
					Spec: privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM,
						Title:    "Platform notice",
					}.Build(),
				}.Build(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(created.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))
		})

		DescribeTable("Rejects invalid creates",
			func(object *privatev1.Notification) {
				_, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: object,
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
			},
			Entry("missing kind", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("missing type", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-type-missing"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Source:      "osac-fulfillment",
					RecipientId: "user-1",
					Title:       "x",
				}.Build(),
			}.Build()),
			Entry("type missing name segment", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-type-short"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement",
					Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("type kind mismatch", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-type-kind"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        "osac.notification.announcement.maintenance",
					Source:      "osac-fulfillment",
					RecipientId: "user-1",
					Title:       "x",
				}.Build(),
			}.Build()),
			Entry("inbox missing recipient", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-inbox"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.event.resource_created",
					Source:   "osac-fulfillment",
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("inbox missing source", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-inbox-source"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        "osac.notification.event.resource_created",
					RecipientId: "user-1",
					Title:       "x",
				}.Build(),
			}.Build()),
			Entry("announcement missing scope", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-ann"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("announcement with recipient", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-ann-recipient"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        "osac.notification.announcement.maintenance",
					Scope:       privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					RecipientId: "user-1",
					Title:       "x",
				}.Build(),
			}.Build()),
			Entry("announcement with source", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-ann-source"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					Source:   "osac-fulfillment",
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("announcement with state", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-ann-state"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					Title:    "x",
					State:    privatev1.NotificationState_NOTIFICATION_STATE_UNREAD,
				}.Build(),
			}.Build()),
			Entry("announcement without a name", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: ""}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					Title:    "x",
				}.Build(),
			}.Build()),
			Entry("announcement with a caller-supplied source announcement", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-ann-source-link"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
					Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:     "osac.notification.announcement.maintenance",
					Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
					Title:    "x",
					SourceAnnouncement: privatev1.NotificationReference_builder{
						Id: "someone-elses-master",
					}.Build(),
				}.Build(),
			}.Build()),
			Entry("inbox row with a source announcement", privatev1.Notification_builder{
				Metadata: privatev1.Metadata_builder{Name: "bad-inbox-source-link"}.Build(),
				Spec: privatev1.NotificationSpec_builder{
					Kind:        privatev1.NotificationKind_NOTIFICATION_KIND_EVENT,
					Severity:    privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
					Type:        "osac.notification.event.resource_created",
					Source:      "osac-fulfillment",
					RecipientId: "user-1",
					Title:       "x",
					SourceAnnouncement: privatev1.NotificationReference_builder{
						Id: "some-master",
					}.Build(),
				}.Build(),
			}.Build()),
		)

		Describe("Announcement fan-out", func() {
			// insertUser seeds one live human user. The username is the login the
			// inbox recipient id must carry.
			insertUser := func(id, username, tenant string) {
				_, err := suiteTx.Exec(ctx,
					`insert into users (id, name, tenant, data)
					values ($1, $1, $2, jsonb_build_object('spec',
					jsonb_build_object('username', $3::text)))`,
					id, tenant, username)
				Expect(err).ToNot(HaveOccurred())
			}

			// copyIDs returns the ids of the live copies of the master announcement.
			copyIDs := func(masterID string) []string {
				rows, err := suiteTx.Query(ctx, `
					select id from notifications
					where deletion_timestamp = 'epoch'
					  and data -> 'spec' -> 'source_announcement' ->> 'id' = $1
					order by id`, masterID)
				Expect(err).ToNot(HaveOccurred())
				defer rows.Close()
				var ids []string
				for rows.Next() {
					var id string
					Expect(rows.Scan(&id)).To(Succeed())
					ids = append(ids, id)
				}
				Expect(rows.Err()).To(Succeed())
				return ids
			}

			tenantAnnouncement := func(name string) *privatev1.Notification {
				response, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, name),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				return response.GetObject()
			}

			It("Fans a tenant announcement out to one copy per user of the tenant", func() {
				insertUser("fanout-user-a", "alice", testTenant)
				insertUser("fanout-user-b", "bob", testTenant)
				createTenant("other-tenant")
				insertUser("fanout-user-c", "carol", "other-tenant")

				master := tenantAnnouncement("fanout-tenant")
				Expect(master.GetSpec().GetRecipientId()).To(BeEmpty())

				ids := copyIDs(master.GetId())
				Expect(ids).To(HaveLen(2))
				recipients := []string{}
				for _, id := range ids {
					fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
					Expect(err).ToNot(HaveOccurred())
					copy := fetched.GetObject()
					Expect(copy.GetMetadata().GetTenant()).To(Equal(testTenant))
					Expect(copy.GetSpec().GetKind()).To(Equal(
						privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT))
					Expect(copy.GetSpec().GetState()).To(Equal(
						privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
					Expect(copy.GetSpec().GetTitle()).To(Equal(master.GetSpec().GetTitle()))
					recipients = append(recipients, copy.GetSpec().GetRecipientId())
				}
				Expect(recipients).To(ConsistOf("alice", "bob"))
			})

			It("Fans a platform announcement out to one copy per user of every tenant", func() {
				insertUser("platform-user-a", "alice", testTenant)
				createTenant("other-tenant")
				insertUser("platform-user-c", "carol", "other-tenant")

				response, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "fanout-platform"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				master := response.GetObject()
				Expect(master.GetMetadata().GetTenant()).To(Equal(auth.SharedTenant))

				ids := copyIDs(master.GetId())
				Expect(ids).To(HaveLen(2))
				// Each copy sits in its recipient's tenant, so the recipient
				// can read and dismiss it inside their own visibility:
				copyTenants := map[string]string{}
				for _, id := range ids {
					fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{Id: id}.Build())
					Expect(err).ToNot(HaveOccurred())
					copyTenants[fetched.GetObject().GetSpec().GetRecipientId()] =
						fetched.GetObject().GetMetadata().GetTenant()
				}
				Expect(copyTenants).To(Equal(map[string]string{
					"alice": testTenant,
					"carol": "other-tenant",
				}))
			})

			It("Deletes a master announcement together with every copy", func() {
				insertUser("delete-user-a", "alice", testTenant)
				master := tenantAnnouncement("fanout-delete")
				Expect(copyIDs(master.GetId())).To(HaveLen(1))

				_, err := server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				Expect(copyIDs(master.GetId())).To(BeEmpty())
				_, err = server.Get(ctx, privatev1.NotificationsGetRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("Deletes a platform master together with its copies across tenants", func() {
				insertUser("delete-user-a", "alice", testTenant)
				createTenant("delete-other-tenant")
				insertUser("delete-user-c", "carol", "delete-other-tenant")

				response, err := server.Create(ctx, privatev1.NotificationsCreateRequest_builder{
					Object: announcementObject(
						privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, "fanout-delete-platform"),
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				master := response.GetObject()
				Expect(copyIDs(master.GetId())).To(HaveLen(2))

				_, err = server.Delete(ctx, privatev1.NotificationsDeleteRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(err).ToNot(HaveOccurred())

				Expect(copyIDs(master.GetId())).To(BeEmpty())
				_, err = server.Get(ctx, privatev1.NotificationsGetRequest_builder{
					Id: master.GetId(),
				}.Build())
				Expect(status.Code(err)).To(Equal(codes.NotFound))
			})

			It("Creates a master with no copies when the tenant has no users", func() {
				master := tenantAnnouncement("fanout-empty")
				Expect(master.GetId()).ToNot(BeEmpty())
				Expect(copyIDs(master.GetId())).To(BeEmpty())
			})

			It("Does not backfill a user created after the announcement", func() {
				insertUser("fanout-late-user", "late-user", testTenant)
				master := tenantAnnouncement("fanout-late")
				// The user that appears after the announcement gets no copy;
				// only the user that existed at create time has one.
				insertUser("fanout-later-user", "later-user", testTenant)

				ids := copyIDs(master.GetId())
				Expect(ids).To(HaveLen(1))
				fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{
					Id: ids[0],
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				Expect(fetched.GetObject().GetSpec().GetRecipientId()).To(Equal("late-user"))
			})

			It("Links each copy to its master through spec.source_announcement", func() {
				insertUser("link-user-a", "alice", testTenant)
				master := tenantAnnouncement("fanout-link")

				ids := copyIDs(master.GetId())
				Expect(ids).To(HaveLen(1))
				fetched, err := server.Get(ctx, privatev1.NotificationsGetRequest_builder{
					Id: ids[0],
				}.Build())
				Expect(err).ToNot(HaveOccurred())
				source := fetched.GetObject().GetSpec().GetSourceAnnouncement()
				Expect(source).ToNot(BeNil())
				Expect(source.GetId()).To(Equal(master.GetId()))
				Expect(source.GetName()).To(Equal(master.GetMetadata().GetName()))
			})

			It("Adds no duplicate copies when the fan-out is retried", func() {
				insertUser("retry-user-a", "alice", testTenant)
				insertUser("retry-user-b", "bob", testTenant)
				master := tenantAnnouncement("fanout-retry")
				Expect(copyIDs(master.GetId())).To(HaveLen(2))

				// A retried fan-out of the same master finds every copy already
				// present; AlreadyExists counts as success, rolls back to its own
				// savepoint, and adds no duplicate:
				Expect(server.fanOutAnnouncement(ctx, master)).To(Succeed())
				Expect(copyIDs(master.GetId())).To(HaveLen(2))

				Expect(copyIDs(master.GetId())).To(HaveLen(2))
			})

			It("Rejects a copy shape the fan-out would never build", func() {
				// The master is created before any user exists, so its own fan-out
				// stores no copy; only the refused shapes below could add one.
				master := tenantAnnouncement("fanout-shape")
				insertUser("shape-user-a", "alice", testTenant)

				copyObject := func(mutate func(spec *privatev1.NotificationSpec_builder)) *privatev1.Notification {
					spec := privatev1.NotificationSpec_builder{
						Kind:     privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT,
						Severity: privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO,
						Type:     "osac.notification.announcement.maintenance",
						Scope:    privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT,
						Title:    "Maintenance",
						SourceAnnouncement: privatev1.NotificationReference_builder{
							Id:   master.GetId(),
							Name: master.GetMetadata().GetName(),
						}.Build(),
					}
					mutate(&spec)
					return privatev1.Notification_builder{
						Metadata: privatev1.Metadata_builder{
							Name: announcementCopyName(master.GetId(), announcementUser{
								username: "alice", tenant: testTenant,
							}),
							Tenant: testTenant,
						}.Build(),
						Spec: spec.Build(),
					}.Build()
				}

				By("rejecting a copy without a recipient")
				_, err := server.Create(withAnnouncementFanout(ctx),
					privatev1.NotificationsCreateRequest_builder{
						Object: copyObject(func(spec *privatev1.NotificationSpec_builder) {
							spec.RecipientId = ""
						}),
					}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(
					ContainSubstring("field 'spec.recipient_id' is required for announcement copies"))

				By("rejecting a copy without a state")
				_, err = server.Create(withAnnouncementFanout(ctx),
					privatev1.NotificationsCreateRequest_builder{
						Object: copyObject(func(spec *privatev1.NotificationSpec_builder) {
							spec.RecipientId = "alice"
						}),
					}.Build())
				Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
				Expect(status.Convert(err).Message()).To(
					ContainSubstring("field 'spec.state' is required for announcement copies"))

				By("storing no copy from the refused shapes")
				Expect(copyIDs(master.GetId())).To(BeEmpty())
			})
		})
	})
})
