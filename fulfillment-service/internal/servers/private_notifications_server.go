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
	"fmt"
	"log/slog"
	"regexp"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// notificationKindSegments maps NotificationKind to the <kind> segment of
// osac.notification.<kind>.<name>.
var notificationKindSegments = map[privatev1.NotificationKind]string{
	privatev1.NotificationKind_NOTIFICATION_KIND_EVENT:        "event",
	privatev1.NotificationKind_NOTIFICATION_KIND_QUOTA:        "quota",
	privatev1.NotificationKind_NOTIFICATION_KIND_BILLING:      "billing",
	privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT: "announcement",
}

// notificationSeveritySegments maps NotificationSeverity to the CloudEvent
// severity attribute values (info | warning | critical).
var notificationSeveritySegments = map[privatev1.NotificationSeverity]string{
	privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_INFO:     notificationSeverityInfo,
	privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_WARNING:  notificationSeverityWarning,
	privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_CRITICAL: notificationSeverityCritical,
}

// notificationScopeSegments maps NotificationScope to the announcement
// CloudEvent scope values the recipient resolver understands.
var notificationScopeSegments = map[privatev1.NotificationScope]string{
	privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT:   "tenant",
	privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM: "platform",
}

// announcementLinkReferenceCode is the SQLSTATE the announcement linkage
// trigger raises when the link names no live master announcement: a master
// deleted while the pipeline is still creating copies. The DAO translates the
// same code to reference errors.
const announcementLinkReferenceCode = "Z0002"

// notificationTypePattern is osac.notification.<kind>.<name> with a nonempty
// lowercase name of letters, digits, and underscores.
var notificationTypePattern = regexp.MustCompile(`^osac\.notification\.([a-z]+)\.([a-z0-9_]+)$`)

// PrivateNotificationsServerBuilder builds PrivateNotificationsServer instances.
type PrivateNotificationsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
	filterDesc        protoreflect.MessageDescriptor
}

var _ privatev1.NotificationsServer = (*PrivateNotificationsServer)(nil)

// PrivateNotificationsServer implements the private Notifications gRPC service.
type PrivateNotificationsServer struct {
	privatev1.UnimplementedNotificationsServer

	logger  *slog.Logger
	generic *GenericServer[*privatev1.Notification]
}

// NewPrivateNotificationsServer creates a builder for the private notifications server.
func NewPrivateNotificationsServer() *PrivateNotificationsServerBuilder {
	return &PrivateNotificationsServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *PrivateNotificationsServerBuilder) SetLogger(value *slog.Logger) *PrivateNotificationsServerBuilder {
	b.logger = value
	return b
}

// SetAttributionLogic sets attribution logic used on create.
func (b *PrivateNotificationsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateNotificationsServerBuilder {
	b.attributionLogic = value
	return b
}

// SetTenancyLogic sets tenancy logic. This is mandatory.
func (b *PrivateNotificationsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateNotificationsServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the metrics registerer.
func (b *PrivateNotificationsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateNotificationsServerBuilder {
	b.metricsRegisterer = value
	return b
}

// SetFilterDesc sets the protobuf message descriptor used for CEL filters.
func (b *PrivateNotificationsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateNotificationsServerBuilder {
	b.filterDesc = value
	return b
}

// Build creates the private notifications server.
func (b *PrivateNotificationsServerBuilder) Build() (result *PrivateNotificationsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	generic, err := NewGenericServer[*privatev1.Notification]().
		SetLogger(b.logger).
		SetService(privatev1.Notifications_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		SetAllowOrder(true).
		AddAllowedTenants(auth.SharedTenant).
		Build()
	if err != nil {
		return
	}
	result = &PrivateNotificationsServer{logger: b.logger, generic: generic}
	return
}

// List returns notifications visible under tenancy rules.
func (s *PrivateNotificationsServer) List(ctx context.Context,
	request *privatev1.NotificationsListRequest) (response *privatev1.NotificationsListResponse, err error) {
	if request.GetOrder() == "" {
		request.SetOrder("metadata.creation_timestamp desc")
	}
	err = s.generic.List(ctx, request, &response)
	return
}

// Get returns one notification by id.
func (s *PrivateNotificationsServer) Get(ctx context.Context,
	request *privatev1.NotificationsGetRequest) (response *privatev1.NotificationsGetResponse, err error) {
	err = s.generic.Get(ctx, request, &response)
	return
}

// Create stores a notification after validating kind/severity and inbox or announcement rules.
// A master announcement enqueues one announcement-kind CloudEvent to the notification
// outbox in the same transaction; the notification pipeline resolves its recipients and
// creates the per-user copies asynchronously. A copy create carrying the pipeline's
// announcement master id stores the copy and its notification_announcement_copies link
// row in one transaction.
func (s *PrivateNotificationsServer) Create(ctx context.Context,
	request *privatev1.NotificationsCreateRequest) (response *privatev1.NotificationsCreateResponse, err error) {
	if request.GetObject() == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object is mandatory")
	}
	if err = s.validateCreate(request.GetObject(), request.GetAnnouncementMasterId()); err != nil {
		return nil, err
	}
	// Apply ownership and state defaults on the request before GenericServer assigns
	// creator/tenant. Candidate preparation cannot change tenant afterward.
	s.applyCreateDefaults(request.GetObject())
	err = s.generic.Create(ctx, request, &response)
	if err != nil {
		return nil, err
	}
	if isDryRun(ctx) {
		return response, nil
	}
	object := response.GetObject()
	if object.GetSpec().GetKind() != privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		return response, nil
	}
	if request.GetAnnouncementMasterId() == "" {
		// Only a master enqueues: a copy arrives carrying the master id.
		if err = s.enqueueAnnouncement(ctx, object); err != nil {
			return nil, err
		}
		return response, nil
	}
	// A pipeline copy: link it to its master in the copy's own transaction, so
	// the link can never point at a copy the pipeline did not store.
	if err = s.linkAnnouncementCopy(ctx,
		request.GetAnnouncementMasterId(), object.GetId(), object.GetMetadata().GetTenant()); err != nil {
		return nil, err
	}
	return response, nil
}

// enqueueAnnouncement writes one announcement-kind CloudEvent to the
// notification outbox, in the master's create transaction. The event carries
// the master's content plus the envelope (master id and scope) the pipeline
// needs to resolve recipients and link the copies it creates. The event has no
// recipients of its own and never matches webhook subscriptions: the
// announcement reaches users through their copies, not through tenant routes.
func (s *PrivateNotificationsServer) enqueueAnnouncement(
	ctx context.Context, master *privatev1.Notification) error {
	typeName, err := s.notificationTypeName(master.GetSpec().GetType())
	if err != nil {
		return err
	}
	severity, err := s.notificationSeveritySegment(master.GetSpec().GetSeverity())
	if err != nil {
		return err
	}
	scope, err := s.notificationScopeSegment(master.GetSpec().GetScope())
	if err != nil {
		return err
	}
	return enqueueNotificationOutbox(ctx, master.GetMetadata().GetTenant(), notificationOutboxPayload{
		Kind:               notificationKindAnnouncement,
		TypeName:           typeName,
		Severity:           severity,
		Title:              master.GetSpec().GetTitle(),
		Description:        master.GetSpec().GetDescription(),
		MatchSubscriptions: false,
		Announcement: &notificationOutboxAnnouncement{
			MasterID: master.GetId(),
			Scope:    scope,
		},
		Resource: s.notificationResource(master.GetSpec().GetObject()),
		Details:  master.GetSpec().GetDetails(),
	})
}

// notificationTypeName returns the <name> segment of an already-validated
// osac.notification.<kind>.<name> type.
func (s *PrivateNotificationsServer) notificationTypeName(typeValue string) (string, error) {
	matches := notificationTypePattern.FindStringSubmatch(typeValue)
	if matches == nil {
		return "", fmt.Errorf("notification type %q does not match osac.notification.<kind>.<name>", typeValue)
	}
	return matches[2], nil
}

// notificationSeveritySegment returns the CloudEvent severity attribute of a severity.
func (s *PrivateNotificationsServer) notificationSeveritySegment(
	severity privatev1.NotificationSeverity) (string, error) {
	segment, ok := notificationSeveritySegments[severity]
	if !ok {
		return "", fmt.Errorf("unsupported notification severity %v", severity)
	}
	return segment, nil
}

// notificationScopeSegment returns the CloudEvent scope value of an announcement scope.
func (s *PrivateNotificationsServer) notificationScopeSegment(
	scope privatev1.NotificationScope) (string, error) {
	segment, ok := notificationScopeSegments[scope]
	if !ok {
		return "", fmt.Errorf("unsupported notification scope %v", scope)
	}
	return segment, nil
}

// notificationResource converts a notification object reference into the
// CloudEvent data.resource shape, keeping the tenant the master's typed
// reference carries. The pipeline restores that tenant on each copy, so a
// copy of a platform announcement — an event riding the shared tenant —
// still points at the tenant the master's reference named. Lifecycle
// producers emit id-only references; their copies fall back to the event
// tenant.
func (s *PrivateNotificationsServer) notificationResource(
	object *privatev1.NotificationObjectReference) *NotificationResource {
	switch {
	case object.GetCluster() != nil:
		return &NotificationResource{
			Cluster: &NotificationLocalRef{
				ID: object.GetCluster().GetId(), Tenant: object.GetCluster().GetTenant(),
			},
		}
	case object.GetComputeInstance() != nil:
		return &NotificationResource{
			ComputeInstance: &NotificationLocalRef{
				ID: object.GetComputeInstance().GetId(), Tenant: object.GetComputeInstance().GetTenant(),
			},
		}
	case object.GetBareMetalInstance() != nil:
		return &NotificationResource{
			BareMetalInstance: &NotificationLocalRef{
				ID: object.GetBareMetalInstance().GetId(), Tenant: object.GetBareMetalInstance().GetTenant(),
			},
		}
	case object.GetSubnet() != nil:
		return &NotificationResource{
			Subnet: &NotificationLocalRef{
				ID: object.GetSubnet().GetId(), Tenant: object.GetSubnet().GetTenant(),
			},
		}
	case object.GetVirtualNetwork() != nil:
		return &NotificationResource{
			VirtualNetwork: &NotificationLocalRef{
				ID: object.GetVirtualNetwork().GetId(), Tenant: object.GetVirtualNetwork().GetTenant(),
			},
		}
	case object.GetExternalIp() != nil:
		return &NotificationResource{
			ExternalIP: &NotificationLocalRef{
				ID: object.GetExternalIp().GetId(), Tenant: object.GetExternalIp().GetTenant(),
			},
		}
	default:
		return nil
	}
}

// linkAnnouncementCopy stores the master↔copy link in the
// notification_announcement_copies helper table, in the same transaction as
// the copy it belongs to. The table's insert trigger rejects a link whose
// master is not a live master announcement, or whose copy is not a live
// announcement copy in the linked tenant; that rejection — a master deleted
// while the pipeline is still creating copies — is terminal for the fan-out,
// so it surfaces as NotFound with the cause logged.
func (s *PrivateNotificationsServer) linkAnnouncementCopy(
	ctx context.Context, masterID, copyID, tenant string) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `
		insert into notification_announcement_copies (master_id, copy_id, tenant)
		values ($1, $2, $3)`, masterID, copyID, tenant)
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == announcementLinkReferenceCode {
		s.logger.ErrorContext(ctx, "Announcement copy linkage rejected by the database",
			slog.String("master_id", masterID),
			slog.String("copy_id", copyID),
			slog.String("tenant", tenant),
			slog.Any("error", err),
		)
		return grpcstatus.Error(grpccodes.NotFound, pgErr.Message)
	}
	return fmt.Errorf("link announcement copy %s to master %s: %w", copyID, masterID, err)
}

// validateCreate enforces the shape of every stored notification. Announcements
// come in exactly two shapes: a master (no recipient) created by an admin, and
// a per-user copy the notification pipeline creates carrying the master id on
// the request. Callers other than the pipeline never create copies, so an
// announcement with a recipient and no master id is rejected.
func (s *PrivateNotificationsServer) validateCreate(
	object *privatev1.Notification, announcementMasterID string) error {
	spec := object.GetSpec()
	if spec == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "object spec is mandatory")
	}
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_UNSPECIFIED {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.kind' is required")
	}
	if spec.GetSeverity() == privatev1.NotificationSeverity_NOTIFICATION_SEVERITY_UNSPECIFIED {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.severity' is required")
	}
	if spec.GetTitle() == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.title' is required")
	}
	if err := validateNotificationType(spec.GetKind(), spec.GetType()); err != nil {
		return err
	}

	if announcementMasterID != "" && spec.GetKind() != privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'announcement_master_id' is only valid for announcements")
	}

	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		if spec.GetScope() == privatev1.NotificationScope_NOTIFICATION_SCOPE_UNSPECIFIED {
			return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.scope' is required for announcements")
		}
		if spec.GetSource() != "" {
			return grpcstatus.Error(grpccodes.InvalidArgument, "announcements must not set spec.source")
		}
		if announcementMasterID == "" {
			if spec.GetRecipientId() != "" {
				return grpcstatus.Error(grpccodes.InvalidArgument,
					"announcements must not set spec.recipient_id; the pipeline creates the copies")
			}
			// A master announcement: no recipient, created by an admin under a
			// caller-chosen name, so a retried create lands on the same row.
			if spec.GetState() != privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
				return grpcstatus.Error(grpccodes.InvalidArgument, "announcements must not set spec.state")
			}
			if object.GetMetadata().GetName() == "" {
				return grpcstatus.Error(grpccodes.InvalidArgument,
					"field 'metadata.name' is required for announcements")
			}
			return nil
		}
		// A pipeline copy: it must look like a normal inbox row.
		if spec.GetRecipientId() == "" {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"field 'spec.recipient_id' is required for announcement copies")
		}
		if spec.GetState() == privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
			return grpcstatus.Error(grpccodes.InvalidArgument,
				"field 'spec.state' is required for announcement copies")
		}
		return nil
	}

	if spec.GetRecipientId() == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.recipient_id' is required for inbox notifications")
	}
	if spec.GetSource() == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.source' is required for inbox notifications")
	}
	return nil
}

func notificationKindSegment(kind privatev1.NotificationKind) (string, error) {
	segment, ok := notificationKindSegments[kind]
	if !ok {
		return "", fmt.Errorf("unsupported notification kind %v", kind)
	}
	return segment, nil
}

// validateNotificationType requires osac.notification.<kind>.<name> with <kind>
// matching spec.kind and <name> nonempty [a-z0-9_]+.
func validateNotificationType(kind privatev1.NotificationKind, typeValue string) error {
	if typeValue == "" {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.type' is required")
	}
	kindSegment, err := notificationKindSegment(kind)
	if err != nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.kind' is required")
	}
	matches := notificationTypePattern.FindStringSubmatch(typeValue)
	if matches == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'spec.type' must match osac.notification.<kind>.<name>")
	}
	if matches[1] != kindSegment {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.type' kind segment must be %q", kindSegment)
	}
	return nil
}

// applyCreateDefaults sets platform announcement tenant and inbox unread state on the
// request object before GenericServer create preparation. A copy keeps the
// recipient's tenant the pipeline assigned: the platform default would move it
// to the shared tenant, where its recipient could not update it.
func (s *PrivateNotificationsServer) applyCreateDefaults(object *privatev1.Notification) {
	spec := object.GetSpec()
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		if spec.GetRecipientId() == "" &&
			spec.GetScope() == privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM {
			metadata := object.GetMetadata()
			if metadata == nil {
				metadata = &privatev1.Metadata{}
				object.SetMetadata(metadata)
			}
			metadata.SetTenant(auth.SharedTenant)
		}
		return
	}
	if spec.GetState() == privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
		spec.SetState(privatev1.NotificationState_NOTIFICATION_STATE_UNREAD)
	}
}

// Update changes only allowed fields. With a filter it applies the masked change to every
// notification the filter matches inside the caller's visibility, ignoring lock and reporting the
// updated count.
func (s *PrivateNotificationsServer) Update(ctx context.Context,
	request *privatev1.NotificationsUpdateRequest) (response *privatev1.NotificationsUpdateResponse, err error) {
	if request.GetFilter() != "" {
		return s.bulkUpdate(ctx, request)
	}
	id := request.GetObject().GetId()
	if id == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object identifier is mandatory")
	}

	getRequest := &privatev1.NotificationsGetRequest{}
	getRequest.SetId(id)
	var getResponse *privatev1.NotificationsGetResponse
	if err = s.generic.Get(ctx, getRequest, &getResponse); err != nil {
		return nil, err
	}
	existing := getResponse.GetObject()
	mask := request.GetUpdateMask()
	// An empty mask is a no-op used by finalizer CAS checks.
	if mask == nil || len(mask.GetPaths()) == 0 {
		response = &privatev1.NotificationsUpdateResponse{}
		response.SetObject(existing)
		return response, nil
	}
	if existing.GetSpec().GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		existing.GetSpec().GetRecipientId() == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "announcements do not support update")
	}
	for _, path := range mask.GetPaths() {
		if normalizeFieldMaskPath(path) != "spec.state" {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "field '%s' is immutable", path)
		}
	}

	merged := proto.Clone(existing).(*privatev1.Notification)
	if request.GetObject().GetSpec() != nil {
		merged.GetSpec().SetState(request.GetObject().GetSpec().GetState())
	}
	if merged.GetSpec().GetState() == privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.state' is required")
	}

	clientVersion := request.GetObject().GetMetadata().GetVersion()
	request.SetObject(merged)
	request.SetUpdateMask(&fieldmaskpb.FieldMask{Paths: []string{"spec.state"}})
	if request.GetObject().GetMetadata() != nil {
		request.GetObject().GetMetadata().SetVersion(clientVersion)
	}

	err = s.generic.Update(ctx, request, &response)
	return
}

// bulkUpdate applies the masked spec.state change to every notification the filter matches inside
// the caller's visibility, in one update. Master announcements never match: like the
// single-object path, they do not support update. lock is ignored: bulk mode has no single
// version to compare. The response reports the number of updated rows.
func (s *PrivateNotificationsServer) bulkUpdate(ctx context.Context,
	request *privatev1.NotificationsUpdateRequest) (response *privatev1.NotificationsUpdateResponse, err error) {
	mask := request.GetUpdateMask()
	if len(mask.GetPaths()) == 0 {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'update_mask' is mandatory when 'filter' is set")
	}
	for _, path := range mask.GetPaths() {
		if normalizeFieldMaskPath(path) != "spec.state" {
			return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "field '%s' is immutable", path)
		}
	}
	state := request.GetObject().GetSpec().GetState()
	if state == privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.state' is required")
	}
	if _, defined := privatev1.NotificationState_value[state.String()]; !defined {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument,
			"field 'spec.state' has an undefined value %d", state)
	}

	// The composition below wraps the caller's filter in parentheses; a
	// syntactically broken expression could otherwise break out of them and
	// change the meaning of the whole filter, so parse it first.
	if err := validateCELSyntax(request.GetFilter()); err != nil {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid filter: %s", err)
	}
	filter := fmt.Sprintf("(%s) && !(%s)", request.GetFilter(), masterAnnouncementFilter())
	bulkResponse, err := s.generic.dao.BulkUpdate().
		SetFilter(filter).
		SetFieldPath("spec.state").
		SetValue(state.String()).
		Do(ctx)
	if err != nil {
		return nil, ConvertDAOErrorToGRPC(err, "update", "")
	}

	response = &privatev1.NotificationsUpdateResponse{}
	response.SetCount(bulkResponse.GetCount())
	return
}

// masterAnnouncementFilter is the CEL predicate that matches master announcements: announcement
// rows without a recipient. Bulk operations exclude them: the single-object update refuses them
// with 'announcements do not support update', and only the single-object delete, which removes
// their copies with them, may delete them.
func masterAnnouncementFilter() string {
	return fmt.Sprintf(
		"this.spec.kind == %d && this.spec.recipient_id == \"\"",
		int32(privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT),
	)
}

// Delete deletes a notification by id, or every notification the filter matches inside the
// caller's visibility. A master announcement takes every copy of it with it: the
// archive_announcement_copies trigger archives the live linked copies under the master's row
// lock, in the same statement that archives the master, so a copy the pipeline is linking
// either commits before the archive and is archived with it, or is rejected by the linkage
// trigger with Z0002. Archiving a copy removes its link rows the same way. In bulk mode
// master announcements never match: their copies survive until the master itself is deleted.
func (s *PrivateNotificationsServer) Delete(ctx context.Context,
	request *privatev1.NotificationsDeleteRequest) (response *privatev1.NotificationsDeleteResponse, err error) {
	if request.GetFilter() != "" {
		return s.bulkDelete(ctx, request)
	}
	if request.GetId() == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object identifier is mandatory")
	}
	err = s.generic.Delete(ctx, request, &response)
	return
}

// bulkDelete deletes every notification the filter matches inside the caller's visibility, in one
// delete. Master announcements never match: only the single-object delete may remove them, because
// it also removes their copies, so a bulk delete leaves both alone. The response reports the number
// of deleted rows.
func (s *PrivateNotificationsServer) bulkDelete(ctx context.Context,
	request *privatev1.NotificationsDeleteRequest) (response *privatev1.NotificationsDeleteResponse, err error) {
	// The composition below wraps the caller's filter in parentheses; a
	// syntactically broken expression could otherwise break out of them and
	// change the meaning of the whole filter, so parse it first.
	if err := validateCELSyntax(request.GetFilter()); err != nil {
		return nil, grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid filter: %s", err)
	}
	filter := fmt.Sprintf("(%s) && !(%s)", request.GetFilter(), masterAnnouncementFilter())
	bulkResponse, err := s.generic.dao.BulkDelete().
		SetFilter(filter).
		Do(ctx)
	if err != nil {
		return nil, ConvertDAOErrorToGRPC(err, "delete", "")
	}

	response = &privatev1.NotificationsDeleteResponse{}
	response.SetCount(bulkResponse.GetCount())
	return
}

// Signal indicates that reconciliation may be required.
func (s *PrivateNotificationsServer) Signal(ctx context.Context,
	request *privatev1.NotificationsSignalRequest) (response *privatev1.NotificationsSignalResponse, err error) {
	err = s.generic.Signal(ctx, request, &response)
	return
}
