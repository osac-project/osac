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
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"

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

// notificationTypePattern is osac.notification.<kind>.<name> with a nonempty
// lowercase name of letters, digits, and underscores.
var notificationTypePattern = regexp.MustCompile(`^osac\.notification\.([a-z]+)\.([a-z0-9_]+)$`)

// announcementFanoutContextKey marks the context the announcement fan-out
// creates its copies under: only that path may set spec.source_announcement.
type announcementFanoutContextKey struct{}

func withAnnouncementFanout(ctx context.Context) context.Context {
	return context.WithValue(ctx, announcementFanoutContextKey{}, true)
}

func isAnnouncementFanout(ctx context.Context) bool {
	isFanout, _ := ctx.Value(announcementFanoutContextKey{}).(bool)
	return isFanout
}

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
	result = &PrivateNotificationsServer{generic: generic}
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
// An announcement also fans out one per-user copy per existing user, in the same transaction.
func (s *PrivateNotificationsServer) Create(ctx context.Context,
	request *privatev1.NotificationsCreateRequest) (response *privatev1.NotificationsCreateResponse, err error) {
	if request.GetObject() == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object is mandatory")
	}
	if err = s.validateCreate(ctx, request.GetObject()); err != nil {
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
	// A copy carries spec.source_announcement, so only a master fans out.
	if object.GetSpec().GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		object.GetSpec().GetSourceAnnouncement() == nil {
		if err = s.fanOutAnnouncement(ctx, object); err != nil {
			return nil, err
		}
	}
	return response, nil
}

// announcementUser is one fan-out target: a login username and its home tenant.
type announcementUser struct {
	username string
	tenant   string
}

// announcementRecipients returns the live human users the announcement reaches:
// every user of the tenant for tenant scope, every user of the platform for
// platform scope. A platform announcement creates one copy per username, not
// one per user row: the same login in several tenants would otherwise get
// several copies the inbox cannot tell apart, and dismissing one would leave
// the others. Users that exist only in the shared or system tenants get no
// copy: a copy stored there can be listed but never dismissed or updated by
// its recipient.
func (s *PrivateNotificationsServer) announcementRecipients(
	ctx context.Context, announcement *privatev1.Notification) ([]announcementUser, error) {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return nil, err
	}
	platform := announcement.GetSpec().GetScope() != privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT
	query := `
		select distinct on (data -> 'spec' ->> 'username')
			data -> 'spec' ->> 'username', tenant
		from users
		where deletion_timestamp = 'epoch'
		  and coalesce(data -> 'spec' ->> 'username', '') <> ''`
	var args []any
	if !platform {
		query += ` and tenant = $1`
		args = append(args, announcement.GetMetadata().GetTenant())
	} else {
		// One copy per username; a deterministic tenant pick for logins that
		// exist in more than one tenant, and no copy for logins that live only
		// in the shared or system tenants.
		query += `
		  and tenant != $1
		  and tenant != $2
		order by data -> 'spec' ->> 'username', tenant`
		args = append(args, auth.SharedTenant, auth.SystemTenant)
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []announcementUser
	for rows.Next() {
		var user announcementUser
		if err = rows.Scan(&user.username, &user.tenant); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// fanOutAnnouncement stores one copy of the master announcement per recipient,
// through the server's own create path so the stored rows satisfy the same
// invariants as any other notification. The copies keep a deterministic name,
// and an AlreadyExists from a retried fan-out counts as success — rolled back
// to its own savepoint, because a unique violation would otherwise abort the
// master's transaction — so a retry adds no duplicates. Everything runs in the
// master's transaction, so a failure rolls the master back with the copies.
// The plan calls this a batch insert; the copies insert one per recipient
// inside the single transaction — same atomicity, and fine at OSAC scale.
func (s *PrivateNotificationsServer) fanOutAnnouncement(
	ctx context.Context, master *privatev1.Notification) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	users, err := s.announcementRecipients(ctx, master)
	if err != nil {
		return err
	}
	for _, user := range users {
		object := proto.Clone(master).(*privatev1.Notification)
		object.SetId("")
		metadata := object.GetMetadata()
		if metadata == nil {
			metadata = &privatev1.Metadata{}
			object.SetMetadata(metadata)
		}
		metadata.SetName(announcementCopyName(master.GetId(), user))
		// The copy lives in the recipient's tenant, never the master's: a
		// platform master is shared-tenant, and a restricted tenant user loses
		// the shared tenant on the mutation-target lookup, which would strand
		// their copy as listed-but-not-updatable.
		metadata.SetTenant(user.tenant)
		spec := object.GetSpec()
		spec.SetRecipientId(user.username)
		spec.SetState(privatev1.NotificationState_NOTIFICATION_STATE_UNREAD)
		spec.SetSourceAnnouncement(&privatev1.NotificationReference{
			Id:   master.GetId(),
			Name: master.GetMetadata().GetName(),
		})
		createErr := tx.Savepoint(ctx, func(spCtx context.Context) error {
			_, err := s.Create(withAnnouncementFanout(spCtx), privatev1.NotificationsCreateRequest_builder{
				Object: object,
			}.Build())
			return err
		})
		if createErr != nil {
			if grpcstatus.Code(createErr) == grpccodes.AlreadyExists {
				continue
			}
			if grpcstatus.Code(createErr) == grpccodes.InvalidArgument {
				return fmt.Errorf("create announcement copy for recipient %q: %w", user.username, createErr)
			}
			return createErr
		}
	}
	return nil
}

// announcementCopyName builds a deterministic, tenant-unique name for one copy.
// The user's tenant tells two same-named users of different tenants apart.
func announcementCopyName(masterID string, user announcementUser) string {
	sum := sha256.Sum256([]byte(masterID + "\x00" + user.username + "\x00" + user.tenant))
	return "n-" + hex.EncodeToString(sum[:16])
}

func (s *PrivateNotificationsServer) validateCreate(ctx context.Context, object *privatev1.Notification) error {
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
	if spec.GetSourceAnnouncement() != nil && !isAnnouncementFanout(ctx) {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'spec.source_announcement' is not accepted in input")
	}

	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		if spec.GetScope() == privatev1.NotificationScope_NOTIFICATION_SCOPE_UNSPECIFIED {
			return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.scope' is required for announcements")
		}
		if spec.GetSourceAnnouncement() == nil {
			// A master announcement: no recipient, created by an admin under a
			// caller-chosen name, so a retried create lands on the same row.
			if spec.GetRecipientId() != "" {
				return grpcstatus.Error(grpccodes.InvalidArgument, "announcements must not set spec.recipient_id")
			}
			if spec.GetSource() != "" {
				return grpcstatus.Error(grpccodes.InvalidArgument, "announcements must not set spec.source")
			}
			if spec.GetState() != privatev1.NotificationState_NOTIFICATION_STATE_UNSPECIFIED {
				return grpcstatus.Error(grpccodes.InvalidArgument, "announcements must not set spec.state")
			}
			if object.GetMetadata().GetName() == "" {
				return grpcstatus.Error(grpccodes.InvalidArgument,
					"field 'metadata.name' is required for announcements")
			}
			return nil
		}
		// A copy the fan-out writes: it must look like a normal inbox row.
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

	if spec.GetSourceAnnouncement() != nil {
		return grpcstatus.Error(grpccodes.InvalidArgument,
			"field 'spec.source_announcement' is only valid for announcements")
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
// recipient's tenant the fan-out assigned: the platform default would move it
// to the shared tenant, where its recipient could not update it.
func (s *PrivateNotificationsServer) applyCreateDefaults(object *privatev1.Notification) {
	spec := object.GetSpec()
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		if spec.GetSourceAnnouncement() == nil &&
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
// caller's visibility. A master announcement takes every copy of it with it, in the same
// transaction, so no reader is left a dangling row. In bulk mode master announcements never match:
// their copies survive until the master itself is deleted.
func (s *PrivateNotificationsServer) Delete(ctx context.Context,
	request *privatev1.NotificationsDeleteRequest) (response *privatev1.NotificationsDeleteResponse, err error) {
	if request.GetFilter() != "" {
		return s.bulkDelete(ctx, request)
	}
	if request.GetId() == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object identifier is mandatory")
	}
	getRequest := &privatev1.NotificationsGetRequest{}
	getRequest.SetId(request.GetId())
	var getResponse *privatev1.NotificationsGetResponse
	if err = s.generic.Get(ctx, getRequest, &getResponse); err != nil {
		return nil, err
	}
	existing := getResponse.GetObject()
	if existing.GetSpec().GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		existing.GetSpec().GetRecipientId() == "" {
		if err = s.deleteAnnouncementCopies(ctx, existing.GetId()); err != nil {
			return nil, err
		}
	}
	err = s.generic.Delete(ctx, request, &response)
	return
}

// deleteAnnouncementCopies removes every live copy whose spec.source_announcement
// names the master, archiving each the way a direct delete would.
func (s *PrivateNotificationsServer) deleteAnnouncementCopies(ctx context.Context, masterID string) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		select id from notifications
		where deletion_timestamp = 'epoch'
		  and data -> 'spec' -> 'source_announcement' ->> 'id' = $1
		for update`, masterID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if _, err = s.generic.dao.Delete().SetId(id).Do(ctx); err != nil {
			return ConvertDAOErrorToGRPC(err, "delete", id)
		}
	}
	return nil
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
