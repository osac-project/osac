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
	"strconv"
	"strings"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// NotificationsServerBuilder builds NotificationsServer instances.
type NotificationsServerBuilder struct {
	logger            *slog.Logger
	attributionLogic  auth.AttributionLogic
	tenancyLogic      auth.TenancyLogic
	metricsRegisterer prometheus.Registerer
}

var _ publicv1.NotificationsServer = (*NotificationsServer)(nil)

// NotificationsServer implements the public Notifications gRPC service.
type NotificationsServer struct {
	publicv1.UnimplementedNotificationsServer

	logger       *slog.Logger
	tenancyLogic auth.TenancyLogic
	delegate     privatev1.NotificationsServer
	inMapper     *GenericMapper[*publicv1.Notification, *privatev1.Notification]
	outMapper    *GenericMapper[*privatev1.Notification, *publicv1.Notification]
}

// NewNotificationsServer creates a builder for the public notifications server.
func NewNotificationsServer() *NotificationsServerBuilder {
	return &NotificationsServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *NotificationsServerBuilder) SetLogger(value *slog.Logger) *NotificationsServerBuilder {
	b.logger = value
	return b
}

// SetAttributionLogic sets attribution logic used on create.
func (b *NotificationsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *NotificationsServerBuilder {
	b.attributionLogic = value
	return b
}

// SetTenancyLogic sets tenancy logic. This is mandatory.
func (b *NotificationsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *NotificationsServerBuilder {
	b.tenancyLogic = value
	return b
}

// SetMetricsRegisterer sets the metrics registerer.
func (b *NotificationsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *NotificationsServerBuilder {
	b.metricsRegisterer = value
	return b
}

// Build creates the public notifications server.
func (b *NotificationsServerBuilder) Build() (result *NotificationsServer, err error) {
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.attributionLogic == nil {
		err = errors.New("attribution logic is mandatory")
		return
	}
	if b.tenancyLogic == nil {
		err = errors.New("tenancy logic is mandatory")
		return
	}

	inMapper, err := NewGenericMapper[*publicv1.Notification, *privatev1.Notification]().
		SetLogger(b.logger).
		SetStrict(true).
		Build()
	if err != nil {
		return
	}
	outMapper, err := NewGenericMapper[*privatev1.Notification, *publicv1.Notification]().
		SetLogger(b.logger).
		SetStrict(false).
		Build()
	if err != nil {
		return
	}

	delegate, err := NewPrivateNotificationsServer().
		SetLogger(b.logger).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc((*publicv1.Notification)(nil).ProtoReflect().Descriptor()).
		Build()
	if err != nil {
		return
	}

	result = &NotificationsServer{
		logger:       b.logger,
		tenancyLogic: b.tenancyLogic,
		delegate:     delegate,
		inMapper:     inMapper,
		outMapper:    outMapper,
	}
	return
}

// List returns notifications visible under tenancy and recipient rules.
func (s *NotificationsServer) List(ctx context.Context,
	request *publicv1.NotificationsListRequest) (response *publicv1.NotificationsListResponse, err error) {
	filter, err := s.visibilityFilterForCaller(ctx, request.GetFilter())
	if err != nil {
		return nil, err
	}

	privateRequest := &privatev1.NotificationsListRequest{}
	privateRequest.SetOffset(request.GetOffset())
	if request.HasLimit() {
		privateRequest.SetLimit(request.GetLimit())
	}
	privateRequest.SetFilter(filter)
	privateRequest.SetOrder(request.GetOrder())

	privateResponse, err := s.delegate.List(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	privateItems := privateResponse.GetItems()
	publicItems := make([]*publicv1.Notification, len(privateItems))
	for i, privateItem := range privateItems {
		publicItem := &publicv1.Notification{}
		err = s.outMapper.Copy(ctx, privateItem, publicItem)
		if err != nil {
			s.logger.ErrorContext(
				ctx,
				"Failed to map private notification to public",
				slog.Any("error", err),
			)
			return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process notifications")
		}
		publicItems[i] = publicItem
	}

	response = &publicv1.NotificationsListResponse{}
	response.SetSize(privateResponse.GetSize())
	response.SetTotal(privateResponse.GetTotal())
	response.SetItems(publicItems)
	return
}

// visibilityFilterForCaller composes the caller's filter with the clause that scopes a request to
// the caller's own rows. Regular users see only what is addressed to them, including their
// announcement copies; master announcements are management records, so each admin class sees only
// the scope it manages — platform admins the platform masters, tenant admins the tenant masters,
// with tenancy isolation keeping tenant admins inside their tenants. List and the bulk Update and
// Delete share it, so a caller can bulk-change only what they could list.
func (s *NotificationsServer) visibilityFilterForCaller(ctx context.Context, userFilter string) (string, error) {
	if userFilter != "" {
		if err := validateCELSyntax(userFilter); err != nil {
			return "", grpcstatus.Errorf(grpccodes.InvalidArgument, "invalid filter: %s", err)
		}
	}
	subject, ok := auth.SubjectFromContextOK(ctx)
	if !ok {
		return userFilter, nil
	}

	recipientClause := fmt.Sprintf("this.spec.recipient_id == %s", strconv.Quote(subject.User))
	if !subject.Tenants.Finite() {
		recipientClause += masterVisibilityArm(privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM, nil)
	} else {
		// Limit the tenant arm to the tenants where the caller holds the
		// tenant-admin role: list permission alone (tenant-user, tenant-reader,
		// tenant-idp-manager) must not expose another tenant's masters.
		var adminTenants []string
		for _, tenant := range subject.TenantAdminTenants {
			if tenant != auth.SystemTenant && tenant != auth.SharedTenant && subject.Tenants.Contains(tenant) {
				adminTenants = append(adminTenants, tenant)
			}
		}
		if len(adminTenants) > 0 {
			recipientClause += masterVisibilityArm(privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT, adminTenants)
		}
	}
	if userFilter == "" {
		return recipientClause, nil
	}
	return fmt.Sprintf("(%s) && (%s)", userFilter, recipientClause), nil
}

// masterVisibilityArm builds the List arm that exposes recipient-less masters
// of one scope to the admin class that manages that scope. Platform admins
// take the platform arm only, matching the delete rules: a platform admin
// never manages tenant announcements, and a tenant admin never manages
// platform ones. The tenant arm is further limited to the given tenants, so
// membership without the tenant-admin role never exposes another tenant's
// masters.
func masterVisibilityArm(scope privatev1.NotificationScope, tenants []string) string {
	arm := fmt.Sprintf(
		"this.spec.kind == %d && this.spec.recipient_id == \"\" && this.spec.scope == %d",
		int32(privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT),
		int32(scope),
	)
	if scope == privatev1.NotificationScope_NOTIFICATION_SCOPE_TENANT {
		quoted := make([]string, 0, len(tenants))
		for _, tenant := range tenants {
			quoted = append(quoted, strconv.Quote(tenant))
		}
		arm += fmt.Sprintf(" && this.metadata.tenant in [%s]", strings.Join(quoted, ", "))
	}
	return fmt.Sprintf(" || (%s)", arm)
}

// Get returns one notification by id.
func (s *NotificationsServer) Get(ctx context.Context,
	request *publicv1.NotificationsGetRequest) (response *publicv1.NotificationsGetResponse, err error) {
	privateRequest := &privatev1.NotificationsGetRequest{}
	privateRequest.SetId(request.GetId())

	privateResponse, err := s.delegate.Get(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	if err = s.authorizePublicRead(ctx, privateResponse.GetObject()); err != nil {
		return nil, err
	}

	publicNotification := &publicv1.Notification{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), publicNotification)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private notification to public",
			slog.Any("error", err),
		)
		return nil, grpcstatus.Errorf(grpccodes.Internal, "failed to process notification")
	}

	response = &publicv1.NotificationsGetResponse{}
	response.SetObject(publicNotification)
	return
}

// Create stores an announcement. Event-driven inbox rows are private-API only.
func (s *NotificationsServer) Create(ctx context.Context,
	request *publicv1.NotificationsCreateRequest) (response *publicv1.NotificationsCreateResponse, err error) {
	publicNotification := request.GetObject()
	if publicNotification == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	if err = s.validatePublicCreate(ctx, publicNotification); err != nil {
		return
	}

	privateNotification := &privatev1.Notification{}
	err = s.inMapper.Copy(ctx, publicNotification, privateNotification)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map public notification to private",
			slog.Any("error", err),
		)
		err = publicInputMappingError(err, "failed to process notification")
		return
	}

	privateRequest := &privatev1.NotificationsCreateRequest{}
	privateRequest.SetObject(privateNotification)
	privateResponse, err := s.delegate.Create(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	createdPublic := &publicv1.Notification{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), createdPublic)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private notification to public",
			slog.Any("error", err),
		)
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process notification")
		return
	}

	response = &publicv1.NotificationsCreateResponse{}
	response.SetObject(createdPublic)
	return
}

func (s *NotificationsServer) validatePublicCreate(ctx context.Context, object *publicv1.Notification) error {
	spec := object.GetSpec()
	if spec == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "object spec is mandatory")
	}
	if spec.GetKind() != publicv1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT {
		return grpcstatus.Error(grpccodes.InvalidArgument, "public Create only accepts announcements")
	}
	if spec.GetScope() == publicv1.NotificationScope_NOTIFICATION_SCOPE_UNSPECIFIED {
		return grpcstatus.Error(grpccodes.InvalidArgument, "field 'spec.scope' is required for announcements")
	}
	switch spec.GetScope() {
	case publicv1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM:
		if auth.SubjectFromContext(ctx).Tenants.Finite() {
			return grpcstatus.Error(grpccodes.PermissionDenied,
				"only platform administrators can create platform announcements")
		}
	case publicv1.NotificationScope_NOTIFICATION_SCOPE_TENANT:
		tenant := object.GetMetadata().GetTenant()
		if tenant == "" {
			var err error
			tenant, err = s.tenancyLogic.DetermineDefaultTenant(ctx)
			if err != nil {
				s.logger.ErrorContext(ctx, "Failed to determine tenant for announcement", slog.Any("error", err))
				return grpcstatus.Error(grpccodes.Internal, "failed to determine announcement tenant")
			}
		}
		if !auth.IsTenantAdmin(ctx, tenant) {
			return grpcstatus.Error(grpccodes.PermissionDenied,
				"only tenant administrators can create tenant announcements")
		}
		// Pin the resolved tenant on the object so the generic create path
		// validates and stores this exact tenant. Resolving the default again
		// there can pick a different tenant from the same assignable set, and
		// then the admin check above would not apply to the stored row.
		object.GetMetadata().SetTenant(tenant)
	}
	return nil
}

// Update changes only allowed fields on inbox items, or applies the masked change to every
// notification the filter matches (delegates mask enforcement to private).
func (s *NotificationsServer) Update(ctx context.Context,
	request *publicv1.NotificationsUpdateRequest) (response *publicv1.NotificationsUpdateResponse, err error) {
	if request.GetFilter() != "" {
		return s.bulkUpdate(ctx, request)
	}
	ctx = withPublicAPIView(ctx)
	if err := validatePublicObjectMetadata(request.GetObject()); err != nil {
		return nil, err
	}

	publicNotification := request.GetObject()
	if publicNotification == nil {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object is mandatory")
		return
	}
	id := publicNotification.GetId()
	if id == "" {
		err = grpcstatus.Errorf(grpccodes.InvalidArgument, "object identifier is mandatory")
		return
	}

	getRequest := &privatev1.NotificationsGetRequest{}
	getRequest.SetId(id)
	getResponse, getErr := s.delegate.Get(ctx, getRequest)
	if getErr != nil {
		return nil, getErr
	}
	if err = s.authorizePublicRead(ctx, getResponse.GetObject()); err != nil {
		return nil, err
	}

	var privateNotification *privatev1.Notification
	updateMask := request.GetUpdateMask()
	if len(updateMask.GetPaths()) > 0 {
		privateNotification = &privatev1.Notification{}
		privateNotification.SetId(id)
	} else {
		privateNotification = getResponse.GetObject()
	}
	err = s.inMapper.Copy(ctx, publicNotification, privateNotification)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map public notification to private",
			slog.Any("error", err),
		)
		err = publicInputMappingError(err, "failed to process notification")
		return
	}

	privateRequest := &privatev1.NotificationsUpdateRequest{}
	privateRequest.SetObject(privateNotification)
	privateRequest.SetUpdateMask(updateMask)
	privateRequest.SetLock(request.GetLock())
	privateResponse, err := s.delegate.Update(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	updatedPublic := &publicv1.Notification{}
	err = s.outMapper.Copy(ctx, privateResponse.GetObject(), updatedPublic)
	if err != nil {
		s.logger.ErrorContext(
			ctx,
			"Failed to map private notification to public",
			slog.Any("error", err),
		)
		err = grpcstatus.Errorf(grpccodes.Internal, "failed to process notification")
		return
	}

	response = &publicv1.NotificationsUpdateResponse{}
	response.SetObject(updatedPublic)
	return
}

// bulkUpdate applies the masked change to every notification the filter matches inside the
// caller's visibility, and reports the updated count. There is no single object to authorize or
// return: the composed filter keeps the request inside the rows the caller could list, and the
// private path reports how many rows changed.
func (s *NotificationsServer) bulkUpdate(ctx context.Context,
	request *publicv1.NotificationsUpdateRequest) (response *publicv1.NotificationsUpdateResponse, err error) {
	if err = validatePublicObjectMetadata(request.GetObject()); err != nil {
		return nil, err
	}

	privateNotification := &privatev1.Notification{}
	if request.GetObject() != nil {
		err = s.inMapper.Copy(ctx, request.GetObject(), privateNotification)
		if err != nil {
			s.logger.ErrorContext(
				ctx,
				"Failed to map public notification to private",
				slog.Any("error", err),
			)
			err = publicInputMappingError(err, "failed to process notification")
			return
		}
	}

	filter, err := s.visibilityFilterForCaller(ctx, request.GetFilter())
	if err != nil {
		return nil, err
	}

	privateRequest := &privatev1.NotificationsUpdateRequest{}
	privateRequest.SetObject(privateNotification)
	privateRequest.SetUpdateMask(request.GetUpdateMask())
	privateRequest.SetFilter(filter)
	privateResponse, err := s.delegate.Update(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	response = &publicv1.NotificationsUpdateResponse{}
	response.SetCount(privateResponse.GetCount())
	return
}

// Delete deletes a notification by id, or every notification the filter matches inside the
// caller's visibility, reporting the deleted count.
func (s *NotificationsServer) Delete(ctx context.Context,
	request *publicv1.NotificationsDeleteRequest) (response *publicv1.NotificationsDeleteResponse, err error) {
	if request.GetFilter() != "" {
		return s.bulkDelete(ctx, request)
	}
	id := request.GetId()
	if id == "" {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "object identifier is mandatory")
	}

	getRequest := &privatev1.NotificationsGetRequest{}
	getRequest.SetId(id)
	getResponse, getErr := s.delegate.Get(ctx, getRequest)
	if getErr != nil {
		return nil, getErr
	}
	if err = s.authorizePublicDelete(ctx, getResponse.GetObject()); err != nil {
		return nil, err
	}

	privateRequest := &privatev1.NotificationsDeleteRequest{}
	privateRequest.SetId(id)
	_, err = s.delegate.Delete(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	response = &publicv1.NotificationsDeleteResponse{}
	return
}

// bulkDelete deletes every notification the filter matches inside the caller's visibility, and
// reports the deleted count. There is no single object to authorize: the composed filter keeps the
// request inside the rows the caller could list, and the private path reports how many rows went.
func (s *NotificationsServer) bulkDelete(ctx context.Context,
	request *publicv1.NotificationsDeleteRequest) (response *publicv1.NotificationsDeleteResponse, err error) {
	filter, err := s.visibilityFilterForCaller(ctx, request.GetFilter())
	if err != nil {
		return nil, err
	}

	privateRequest := &privatev1.NotificationsDeleteRequest{}
	privateRequest.SetFilter(filter)
	privateResponse, err := s.delegate.Delete(ctx, privateRequest)
	if err != nil {
		return nil, err
	}

	response = &publicv1.NotificationsDeleteResponse{}
	response.SetCount(privateResponse.GetCount())
	return
}

// authorizePublicRead returns NotFound unless the caller may see the notification.
func (s *NotificationsServer) authorizePublicRead(ctx context.Context,
	notification *privatev1.Notification) error {
	if !s.isRecipientVisible(ctx, notification) {
		return grpcstatus.Error(grpccodes.NotFound, "object not found")
	}
	return nil
}

// authorizePublicDelete allows announcement delete for admins. A recipient
// dismisses their own copy. Inbox delete uses read rules.
func (s *NotificationsServer) authorizePublicDelete(ctx context.Context,
	notification *privatev1.Notification) error {
	spec := notification.GetSpec()
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		spec.GetRecipientId() == "" {
		if !s.canManageAnnouncement(ctx, spec.GetScope(), notification.GetMetadata().GetTenant()) {
			return grpcstatus.Error(grpccodes.PermissionDenied, "announcement delete is not allowed")
		}
	}
	return s.authorizePublicRead(ctx, notification)
}

// canManageAnnouncement reports whether the caller may delete an announcement of the given scope.
// Platform administrators manage platform scope only; tenant scope requires the
// built-in Tenant Admin role in the announcement's tenant.
func (s *NotificationsServer) canManageAnnouncement(ctx context.Context,
	scope privatev1.NotificationScope, tenant string) bool {
	subject := auth.SubjectFromContext(ctx)
	if scope == privatev1.NotificationScope_NOTIFICATION_SCOPE_PLATFORM {
		return !subject.Tenants.Finite()
	}
	return auth.IsTenantAdmin(ctx, tenant)
}

// isRecipientVisible reports whether the caller may see this inbox row or announcement.
// Inbox rows and announcement copies are visible only to their recipient; master
// announcements follow the same scope rules as their deletion, so only the
// admin class that manages the scope can fetch a master by id.
func (s *NotificationsServer) isRecipientVisible(ctx context.Context,
	notification *privatev1.Notification) bool {
	spec := notification.GetSpec()
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		spec.GetRecipientId() == "" {
		return s.canManageAnnouncement(ctx, spec.GetScope(), notification.GetMetadata().GetTenant())
	}
	subject, ok := auth.SubjectFromContextOK(ctx)
	if !ok {
		return false
	}
	if spec.GetKind() == privatev1.NotificationKind_NOTIFICATION_KIND_ANNOUNCEMENT &&
		spec.GetRecipientId() == "" {
		if !subject.Tenants.Finite() {
			return true
		}
		return auth.IsTenantAdmin(ctx, notification.GetMetadata().GetTenant())
	}
	return spec.GetRecipientId() == subject.User
}
