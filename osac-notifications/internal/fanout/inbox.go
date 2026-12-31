/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package fanout

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/osac-notifications/internal/cevent"
	"github.com/osac-project/osac/osac-notifications/internal/grant"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const createTimeout = 30 * time.Second

// ErrNonRetryable marks fan-out failures that should not stay pending (failed + DLQ).
var ErrNonRetryable = errors.New("non-retryable")

// NotificationsCreateClient creates inbox notifications via the private API.
type NotificationsCreateClient interface {
	Create(ctx context.Context, request *privatev1.NotificationsCreateRequest,
		opts ...grpc.CallOption) (*privatev1.NotificationsCreateResponse, error)
}

// Inbox creates one Notification per USER recipient.
type Inbox struct {
	logger        slog.Logger
	client        NotificationsCreateClient
	announcements *grant.AnnouncementResolver
}

// NewInbox builds an inbox fan-out helper.
func NewInbox(logger *slog.Logger, client NotificationsCreateClient) *Inbox {
	if logger == nil {
		logger = slog.Default()
	}
	return &Inbox{logger: *logger, client: client}
}

// WithAnnouncementResolver attaches the resolver that expands an announcement
// scope into its recipients. The announcement fan-out is disabled without it.
func (i *Inbox) WithAnnouncementResolver(value *grant.AnnouncementResolver) *Inbox {
	if i != nil {
		i.announcements = value
	}
	return i
}

// FanOut creates inbox rows for USER recipients. An announcement resolves its
// recipients from its scope and creates one linked copy per user instead.
// AlreadyExists is treated as success.
func (i *Inbox) FanOut(ctx context.Context, accepted *cevent.Accepted) error {
	if i == nil || i.client == nil {
		return fmt.Errorf("inbox fan-out is not configured")
	}
	kind, err := cevent.KindFromSegment(accepted.Kind)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNonRetryable, err)
	}
	severity, err := cevent.SeverityFromSegment(accepted.Severity)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNonRetryable, err)
	}
	if accepted.Kind == cevent.KindAnnouncement {
		return i.createAnnouncementCopies(ctx, accepted, kind, severity)
	}

	userIDs := cevent.UserRecipientIDs(accepted.Data.Recipients)
	if len(userIDs) == 0 {
		// Recipient-less events are valid when subscription matching is
		// enabled; they simply produce no inbox rows.
		return nil
	}

	resource := cevent.MapResource(accepted.Tenant, accepted.Data.Resource)
	for _, userID := range userIDs {
		object := privatev1.Notification_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   inboxName(accepted.Source, accepted.ID, userID),
				Tenant: accepted.Tenant,
			}.Build(),
			Spec: privatev1.NotificationSpec_builder{
				Kind:        kind,
				Severity:    severity,
				Type:        accepted.Type,
				Title:       accepted.Data.Title,
				Source:      accepted.Source,
				RecipientId: userID,
			}.Build(),
		}.Build()
		if accepted.Data.Description != "" {
			object.GetSpec().SetDescription(accepted.Data.Description)
		}
		if resource != nil {
			object.GetSpec().SetObject(resource)
		}
		if len(accepted.Data.Details) > 0 {
			details := make(map[string]string, len(accepted.Data.Details))
			for k, v := range accepted.Data.Details {
				details[k] = fmt.Sprint(v)
			}
			object.GetSpec().SetDetails(details)
		}

		createCtx, cancel := context.WithTimeout(ctx, createTimeout)
		_, err := i.client.Create(createCtx, privatev1.NotificationsCreateRequest_builder{
			Object: object,
		}.Build())
		cancel()
		if err != nil {
			if grpcstatus.Code(err) == grpccodes.AlreadyExists {
				continue
			}
			wrapped := fmt.Errorf("create inbox notification for recipient %q: %w", userID, err)
			// DeadlineExceeded is transient, not Permanent.
			if permanentGRPC(err) {
				return fmt.Errorf("%w: %w", ErrNonRetryable, wrapped)
			}
			return wrapped
		}
	}
	return nil
}

// createAnnouncementCopies creates one copy of the master announcement per
// user the scope resolves, through the private API. Each copy carries the
// master id so the private Create stores the notification_announcement_copies
// link row in the same transaction as the copy, and the copy lives in the
// recipient's tenant so reading and dismissing it stays inside the
// recipient's own visibility. The deterministic name dedupes the
// at-least-once retries.
func (i *Inbox) createAnnouncementCopies(ctx context.Context, accepted *cevent.Accepted,
	kind privatev1.NotificationKind, severity privatev1.NotificationSeverity) error {
	master := accepted.Data.Announcement
	if master == nil {
		return fmt.Errorf("%w: announcement event carries no envelope", ErrNonRetryable)
	}
	scope, err := cevent.ScopeFromSegment(master.Scope)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNonRetryable, err)
	}
	recipients, err := i.announcements.Recipients(ctx, scope, accepted.Tenant)
	if err != nil {
		return fmt.Errorf("resolve announcement recipients: %w", err)
	}
	resource := cevent.MapResource(accepted.Tenant, accepted.Data.Resource)
	for _, recipient := range recipients {
		object := privatev1.Notification_builder{
			Metadata: privatev1.Metadata_builder{
				Name:   inboxName(accepted.Source, master.MasterID, recipient.Username),
				Tenant: recipient.Tenant,
			}.Build(),
			Spec: privatev1.NotificationSpec_builder{
				Kind:        kind,
				Severity:    severity,
				Type:        accepted.Type,
				Title:       accepted.Data.Title,
				Scope:       scope,
				RecipientId: recipient.Username,
				State:       privatev1.NotificationState_NOTIFICATION_STATE_UNREAD,
			}.Build(),
		}.Build()
		if accepted.Data.Description != "" {
			object.GetSpec().SetDescription(accepted.Data.Description)
		}
		if resource != nil {
			object.GetSpec().SetObject(resource)
		}
		if len(accepted.Data.Details) > 0 {
			details := make(map[string]string, len(accepted.Data.Details))
			for k, v := range accepted.Data.Details {
				details[k] = fmt.Sprint(v)
			}
			object.GetSpec().SetDetails(details)
		}

		createCtx, cancel := context.WithTimeout(ctx, createTimeout)
		_, err := i.client.Create(createCtx, privatev1.NotificationsCreateRequest_builder{
			Object:               object,
			AnnouncementMasterId: master.MasterID,
		}.Build())
		cancel()
		if err != nil {
			if grpcstatus.Code(err) == grpccodes.AlreadyExists {
				continue
			}
			wrapped := fmt.Errorf("create announcement copy for recipient %q: %w", recipient.Username, err)
			if permanentGRPC(err) {
				return fmt.Errorf("%w: %w", ErrNonRetryable, wrapped)
			}
			return wrapped
		}
	}
	return nil
}

// inboxName builds a deterministic RFC 1123 DNS label from source, event ID, and
// recipient ID. The result is always "n-" plus 32 lowercase hex characters (34 total).
func inboxName(source, eventID, recipientID string) string {
	sum := sha256.Sum256([]byte(source + "\x00" + eventID + "\x00" + recipientID))
	return "n-" + hex.EncodeToString(sum[:16])
}

func permanentGRPC(err error) bool {
	switch grpcstatus.Code(err) {
	case grpccodes.InvalidArgument, grpccodes.NotFound, grpccodes.PermissionDenied,
		grpccodes.FailedPrecondition, grpccodes.Unimplemented:
		return true
	default:
		return false
	}
}

// Permanent reports whether fan-out should stop retrying (failed status + DLQ).
func Permanent(err error) bool {
	return err != nil && errors.Is(err, ErrNonRetryable)
}
