/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package fanout_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/fanout"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type fakeClient struct {
	calls   []*privatev1.NotificationsCreateRequest
	err     error
	errOnce error
}

func (f *fakeClient) Create(_ context.Context, request *privatev1.NotificationsCreateRequest,
	_ ...grpc.CallOption) (*privatev1.NotificationsCreateResponse, error) {
	f.calls = append(f.calls, request)
	if f.errOnce != nil {
		err := f.errOnce
		f.errOnce = nil
		return nil, err
	}
	if f.err != nil {
		return nil, f.err
	}
	return &privatev1.NotificationsCreateResponse{}, nil
}

// fakeUsersClient lists a fixed user set for the recipient resolver.
type fakeUsersClient struct {
	users []*privatev1.User
}

func (f *fakeUsersClient) List(_ context.Context, _ *privatev1.UsersListRequest,
	_ ...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	response := &privatev1.UsersListResponse{}
	response.SetSize(int32(len(f.users)))
	response.SetTotal(int32(len(f.users)))
	response.SetItems(f.users)
	return response, nil
}

func userOf(username, tenant string) *privatev1.User {
	return privatev1.User_builder{
		Id: "user-" + username,
		Metadata: privatev1.Metadata_builder{
			Name:   "user-" + username,
			Tenant: tenant,
		}.Build(),
		Spec: privatev1.UserSpec_builder{
			Username: username,
			Enabled:  true,
		}.Build(),
	}.Build()
}

func announcementAccepted() *cevent.Accepted {
	return &cevent.Accepted{
		Tenant:   "acme",
		Source:   "osac-fulfillment",
		ID:       "evt-announcement-1",
		Kind:     "announcement",
		Type:     "osac.notification.announcement.maintenance",
		Severity: "info",
		Data: cevent.Data{
			Title: "Maintenance",
			Announcement: &cevent.Announcement{
				MasterID: "master-1",
				Scope:    cevent.ScopeTenant,
			},
		},
	}
}

func expectedInboxName(source, eventID, recipientID string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + eventID + "\x00" + recipientID))
	return "n-" + hex.EncodeToString(sum[:16])
}

var dns1123Label = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var _ = Describe("Inbox fan-out", func() {
	It("creates one notification per USER recipient", func() {
		client := &fakeClient{}
		inbox := fanout.NewInbox(slog.Default(), client)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       "evt-1",
			Kind:     "event",
			Type:     "osac.notification.event.resource_created",
			Severity: "info",
			Data: cevent.Data{
				Title: "Ready",
				Recipients: []cevent.Recipient{
					{Type: "user", ID: "u1"},
					{Type: "group", ID: "g1"},
					{Type: "user", ID: "u2"},
				},
			},
		}
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(2))
		Expect(client.calls[0].GetObject().GetSpec().GetRecipientId()).To(Equal("u1"))
		Expect(client.calls[1].GetObject().GetSpec().GetRecipientId()).To(Equal("u2"))
		Expect(client.calls[0].GetObject().GetMetadata().GetTenant()).To(Equal("acme"))
		Expect(client.calls[0].GetObject().GetSpec().GetKind()).To(Equal(
			privatev1.NotificationKind_NOTIFICATION_KIND_EVENT))
		Expect(client.calls[0].GetObject().GetMetadata().GetName()).To(Equal(
			expectedInboxName("osac-fulfillment", "evt-1", "u1")))
		Expect(client.calls[1].GetObject().GetMetadata().GetName()).To(Equal(
			expectedInboxName("osac-fulfillment", "evt-1", "u2")))
		Expect(client.calls[0].GetObject().GetMetadata().GetName()).NotTo(Equal(
			client.calls[1].GetObject().GetMetadata().GetName()))
	})

	It("creates no inbox rows for recipient-less events", func() {
		client := &fakeClient{}
		inbox := fanout.NewInbox(slog.Default(), client)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       "evt-no-recipients",
			Kind:     "quota",
			Type:     "osac.notification.quota.warning",
			Severity: "warning",
			Data: cevent.Data{
				Title: "Quota warning",
			},
		}
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(BeEmpty())
	})

	DescribeTable("maps producer kinds to notification kinds",
		func(kind, typeValue string, expected privatev1.NotificationKind) {
			client := &fakeClient{}
			inbox := fanout.NewInbox(slog.Default(), client)
			accepted := &cevent.Accepted{
				Tenant:   "acme",
				Source:   "osac-fulfillment",
				ID:       "evt-kind",
				Kind:     kind,
				Type:     typeValue,
				Severity: "info",
				Data: cevent.Data{
					Title:      "Ready",
					Recipients: []cevent.Recipient{{Type: "user", ID: "u1"}},
				},
			}
			Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
			Expect(client.calls).To(HaveLen(1))
			Expect(client.calls[0].GetObject().GetSpec().GetKind()).To(Equal(expected))
		},
		Entry("event", "event", "osac.notification.event.resource_created",
			privatev1.NotificationKind_NOTIFICATION_KIND_EVENT),
		Entry("quota", "quota", "osac.notification.quota.warning",
			privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA),
		Entry("billing", "billing", "osac.notification.billing.low_balance",
			privatev1.NotificationKind_NOTIFICATION_KIND_BILLING),
	)

	It("treats AlreadyExists as success", func() {
		client := &fakeClient{errOnce: grpcstatus.Error(grpccodes.AlreadyExists, "exists")}
		inbox := fanout.NewInbox(slog.Default(), client)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       "evt-1",
			Kind:     "event",
			Type:     "osac.notification.event.resource_created",
			Severity: "info",
			Data: cevent.Data{
				Title:      "Ready",
				Recipients: []cevent.Recipient{{Type: "user", ID: "u1"}},
			},
		}
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(1))
	})

	It("treats Unauthenticated as retryable, not permanent", func() {
		client := &fakeClient{err: grpcstatus.Error(grpccodes.Unauthenticated, "expired")}
		inbox := fanout.NewInbox(slog.Default(), client)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       "evt-1",
			Kind:     "event",
			Type:     "osac.notification.event.resource_created",
			Severity: "info",
			Data: cevent.Data{
				Title:      "Ready",
				Recipients: []cevent.Recipient{{Type: "user", ID: "u1"}},
			},
		}
		err := inbox.FanOut(context.Background(), accepted)
		Expect(err).To(HaveOccurred())
		Expect(fanout.Permanent(err)).To(BeFalse())
	})

	It("creates a valid DNS metadata.name for UUID event and recipient IDs", func() {
		client := &fakeClient{}
		inbox := fanout.NewInbox(slog.Default(), client)
		const (
			eventID     = "550e8400-e29b-41d4-a716-446655440000"
			recipientID = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
		)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       eventID,
			Kind:     "event",
			Type:     "osac.notification.event.resource_created",
			Severity: "info",
			Data: cevent.Data{
				Title:      "Ready",
				Recipients: []cevent.Recipient{{Type: "user", ID: recipientID}},
			},
		}
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(1))
		name := client.calls[0].GetObject().GetMetadata().GetName()
		Expect(name).To(Equal(expectedInboxName("osac-fulfillment", eventID, recipientID)))
		Expect(len(name)).To(BeNumerically("<=", 63))
		Expect(dns1123Label.MatchString(name)).To(BeTrue())
	})

	It("is deterministic for the same inputs", func() {
		client := &fakeClient{}
		inbox := fanout.NewInbox(slog.Default(), client)
		accepted := &cevent.Accepted{
			Tenant:   "acme",
			Source:   "osac-fulfillment",
			ID:       "evt-1",
			Kind:     "event",
			Type:     "osac.notification.event.resource_created",
			Severity: "info",
			Data: cevent.Data{
				Title:      "Ready",
				Recipients: []cevent.Recipient{{Type: "user", ID: "u1"}},
			},
		}
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(2))
		Expect(client.calls[0].GetObject().GetMetadata().GetName()).To(Equal(
			client.calls[1].GetObject().GetMetadata().GetName()))
	})
})

var _ = Describe("Announcement fan-out", func() {
	newAnnouncementInbox := func(client *fakeClient, users *fakeUsersClient) *fanout.Inbox {
		return fanout.NewInbox(slog.Default(), client).
			WithAnnouncementResolver(grant.NewAnnouncementResolver(users))
	}

	It("creates one linked copy per resolved recipient", func() {
		client := &fakeClient{}
		users := &fakeUsersClient{users: []*privatev1.User{
			userOf("alice", "acme"),
			userOf("bob", "acme"),
		}}
		inbox := newAnnouncementInbox(client, users)

		Expect(inbox.FanOut(context.Background(), announcementAccepted())).To(Succeed())
		Expect(client.calls).To(HaveLen(2))
		for i, username := range []string{"alice", "bob"} {
			call := client.calls[i]
			Expect(call.GetAnnouncementMasterId()).To(Equal("master-1"))
			copy := call.GetObject()
			Expect(copy.GetMetadata().GetTenant()).To(Equal("acme"))
			Expect(copy.GetMetadata().GetName()).To(Equal(
				expectedInboxName("osac-fulfillment", "master-1", username)))
			Expect(copy.GetSpec().GetKind()).To(Equal(
				privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT))
			Expect(copy.GetSpec().GetScope()).To(Equal(
				privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT))
			Expect(copy.GetSpec().GetState()).To(Equal(
				privatev1.NotificationState_NOTIFICATION_STATE_UNREAD))
			Expect(copy.GetSpec().GetTitle()).To(Equal("Maintenance"))
			Expect(copy.GetSpec().GetRecipientId()).To(Equal(username))
		}
	})

	It("creates no copies when the scope resolves no recipients", func() {
		client := &fakeClient{}
		inbox := newAnnouncementInbox(client, &fakeUsersClient{})

		Expect(inbox.FanOut(context.Background(), announcementAccepted())).To(Succeed())
		Expect(client.calls).To(BeEmpty())
	})

	It("keeps a platform copy in the recipient's tenant", func() {
		client := &fakeClient{}
		users := &fakeUsersClient{users: []*privatev1.User{
			userOf("alice", "acme"),
			userOf("carol", "other"),
		}}
		inbox := newAnnouncementInbox(client, users)
		accepted := announcementAccepted()
		accepted.Tenant = "shared"
		accepted.Data.Announcement.Scope = cevent.ScopePlatform

		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(2))
		Expect(client.calls[0].GetObject().GetMetadata().GetTenant()).To(Equal("acme"))
		Expect(client.calls[0].GetObject().GetSpec().GetScope()).To(Equal(
			privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM))
		Expect(client.calls[1].GetObject().GetMetadata().GetTenant()).To(Equal("other"))
	})

	It("carries the announcement object reference and details onto the copy", func() {
		client := &fakeClient{}
		users := &fakeUsersClient{users: []*privatev1.User{userOf("alice", "acme")}}
		inbox := newAnnouncementInbox(client, users)
		accepted := announcementAccepted()
		accepted.Data.Description = "Sunday window"
		accepted.Data.Details = map[string]any{"window": "sunday"}
		accepted.Data.Resource = &cevent.Resource{Cluster: &cevent.LocalRef{ID: "cluster-1"}}

		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(1))
		spec := client.calls[0].GetObject().GetSpec()
		Expect(spec.GetDescription()).To(Equal("Sunday window"))
		Expect(spec.GetDetails()).To(Equal(map[string]string{"window": "sunday"}))
		Expect(spec.GetObject().GetCluster().GetId()).To(Equal("cluster-1"))
		Expect(spec.GetObject().GetCluster().GetTenant()).To(Equal("acme"))
		Expect(spec.GetSource()).To(BeEmpty())
	})

	It("keeps the master's reference tenant on a platform copy", func() {
		// A platform announcement rides the shared tenant, so the event's
		// tenant must not become the reference's tenant: the copy keeps the
		// tenant the master's reference carried, or the reference would
		// resolve nowhere.
		client := &fakeClient{}
		users := &fakeUsersClient{users: []*privatev1.User{userOf("carol", "other")}}
		inbox := newAnnouncementInbox(client, users)
		accepted := announcementAccepted()
		accepted.Tenant = "shared"
		accepted.Data.Announcement.Scope = cevent.ScopePlatform
		accepted.Data.Resource = &cevent.Resource{Cluster: &cevent.LocalRef{ID: "cluster-1", Tenant: "acme"}}

		Expect(inbox.FanOut(context.Background(), accepted)).To(Succeed())
		Expect(client.calls).To(HaveLen(1))
		Expect(client.calls[0].GetObject().GetMetadata().GetTenant()).To(Equal("other"))
		ref := client.calls[0].GetObject().GetSpec().GetObject()
		Expect(ref.GetCluster().GetId()).To(Equal("cluster-1"))
		Expect(ref.GetCluster().GetTenant()).To(Equal("acme"))
	})

	It("treats AlreadyExists on a copy as success", func() {
		client := &fakeClient{errOnce: grpcstatus.Error(grpccodes.AlreadyExists, "exists")}
		users := &fakeUsersClient{users: []*privatev1.User{userOf("alice", "acme")}}
		inbox := newAnnouncementInbox(client, users)

		Expect(inbox.FanOut(context.Background(), announcementAccepted())).To(Succeed())
		Expect(client.calls).To(HaveLen(1))
	})

	It("marks a rejected copy permanent so the intent stops retrying", func() {
		client := &fakeClient{err: grpcstatus.Error(grpccodes.NotFound, "master gone")}
		users := &fakeUsersClient{users: []*privatev1.User{userOf("alice", "acme")}}
		inbox := newAnnouncementInbox(client, users)

		err := inbox.FanOut(context.Background(), announcementAccepted())
		Expect(err).To(HaveOccurred())
		Expect(fanout.Permanent(err)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("create announcement copy for recipient")))
	})

	It("fails loudly when no resolver is configured", func() {
		client := &fakeClient{}
		inbox := fanout.NewInbox(slog.Default(), client)

		err := inbox.FanOut(context.Background(), announcementAccepted())
		Expect(err).To(HaveOccurred())
		Expect(err).To(MatchError(ContainSubstring("announcement recipient resolver is not configured")))
	})

	It("fails loudly when the announcement carries no envelope", func() {
		client := &fakeClient{}
		users := &fakeUsersClient{users: []*privatev1.User{userOf("alice", "acme")}}
		inbox := newAnnouncementInbox(client, users)
		accepted := announcementAccepted()
		accepted.Data.Announcement = nil

		err := inbox.FanOut(context.Background(), accepted)
		Expect(err).To(HaveOccurred())
		Expect(fanout.Permanent(err)).To(BeTrue())
		Expect(err).To(MatchError(ContainSubstring("carries no envelope")))
	})

	It("retries a resolver failure as transient", func() {
		client := &fakeClient{}
		inbox := newAnnouncementInbox(client, &failingUsersClient{})

		err := inbox.FanOut(context.Background(), announcementAccepted())
		Expect(err).To(HaveOccurred())
		Expect(fanout.Permanent(err)).To(BeFalse())
		Expect(err).To(MatchError(ContainSubstring("resolve announcement recipients")))
	})
})

// failingUsersClient fails every List call.
type failingUsersClient struct{}

func (f *failingUsersClient) List(context.Context, *privatev1.UsersListRequest,
	...grpc.CallOption) (*privatev1.UsersListResponse, error) {
	return nil, errors.New("users unavailable")
}
