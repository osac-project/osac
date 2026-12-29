/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// auditReadTenancyLogic applies the method-authorized tenant or platform scope
// to ordinary record ownership or the verified target of a sanitized on-behalf
// completion. HomeTenant is not an authorization grant.
type auditReadTenancyLogic struct{}

func (auditReadTenancyLogic) DetermineAssignableTenants(context.Context) (collections.Set[string], error) {
	return collections.NewSet[string](), nil
}

func (auditReadTenancyLogic) DetermineDefaultTenant(context.Context) (string, error) {
	return "", errors.New("audit records cannot be created through the read DAO")
}

func (auditReadTenancyLogic) DetermineVisibility(ctx context.Context) (*auth.Visibility, error) {
	subject, ok := auth.SubjectFromContextOK(ctx)
	if !ok || subject == nil {
		return nil, errors.New("authenticated subject is mandatory")
	}
	visibility := auth.NewVisibility().SetSystemProjectsHidden(false)
	if subject.PlatformScoped {
		visibility.SetTotal(true)
	} else if subject.Tenant != "" {
		visibility.SetTotalProjectVisibility(subject.Tenant)
	}
	return visibility.Build()
}

// AuditRecordsServer implements the public, read-only AuditRecords API.
type AuditRecordsServer struct {
	publicv1.UnimplementedAuditRecordsServer
	logger *slog.Logger
	dao    *dao.GenericDAO[*privatev1.AuditRecord]
	mapper *GenericMapper[*privatev1.AuditRecord, *publicv1.AuditRecord]
}

type AuditRecordsServerBuilder struct {
	logger *slog.Logger
}

var _ publicv1.AuditRecordsServer = (*AuditRecordsServer)(nil)

// NewAuditRecordsServer creates a builder for the public AuditRecords server.
func NewAuditRecordsServer() *AuditRecordsServerBuilder {
	return &AuditRecordsServerBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *AuditRecordsServerBuilder) SetLogger(value *slog.Logger) *AuditRecordsServerBuilder {
	b.logger = value
	return b
}

// Build creates the public AuditRecords server.
func (b *AuditRecordsServerBuilder) Build() (*AuditRecordsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	mapper, err := NewGenericMapper[*privatev1.AuditRecord, *publicv1.AuditRecord]().
		SetLogger(b.logger).
		AddIgnoredFields("osac.private.v1.AuditRecord.actor").
		Build()
	if err != nil {
		return nil, fmt.Errorf("create audit record mapper: %w", err)
	}
	auditDAO, err := dao.NewGenericDAO[*privatev1.AuditRecord]().
		SetLogger(b.logger).
		SetFilterDesc((*publicv1.AuditRecord)(nil).ProtoReflect().Descriptor()).
		SetTenancyLogic(auditReadTenancyLogic{}).
		Build()
	if err != nil {
		return nil, fmt.Errorf("create audit record DAO: %w", err)
	}
	return &AuditRecordsServer{logger: b.logger, dao: auditDAO, mapper: mapper}, nil
}

// List returns audit records within the caller's method-authorized tenant or platform scope.
func (s *AuditRecordsServer) List(ctx context.Context, request *publicv1.AuditRecordsListRequest) (
	*publicv1.AuditRecordsListResponse, error,
) {
	if request == nil {
		request = &publicv1.AuditRecordsListRequest{}
	}
	list := s.dao.List().
		SetFilter(request.GetFilter()).
		SetOffset(request.GetOffset())
	if request.HasLimit() {
		list.SetLimit(request.GetLimit())
	}
	page, err := list.Do(ctx)
	if err != nil {
		var invalidFilter *dao.ErrInvalidFilter
		var validation *dao.ErrValidation
		switch {
		case errors.As(err, &invalidFilter), errors.As(err, &validation):
			return nil, status.Error(codes.InvalidArgument, err.Error())
		default:
			s.logger.ErrorContext(ctx, "Failed to list audit records", slog.Any("error", err))
			return nil, status.Error(codes.Internal, "failed to list audit records")
		}
	}
	response := &publicv1.AuditRecordsListResponse{}
	response.SetSize(page.GetSize())
	response.SetTotal(page.GetTotal())
	items := make([]*publicv1.AuditRecord, 0, len(page.GetItems()))
	for _, item := range page.GetItems() {
		record := &publicv1.AuditRecord{}
		if err := s.mapper.Copy(ctx, item, record); err != nil {
			s.logger.ErrorContext(ctx, "Failed to map audit record", slog.Any("error", err))
			return nil, status.Error(codes.Internal, "failed to list audit records")
		}
		record.SetActor(mapAuditActor(item.GetActor()))
		items = append(items, record)
	}
	response.SetItems(items)
	return response, nil
}

// mapAuditActor projects historical identity fields for an already-authorized record.
// Unlike target references, actor snapshots must not depend on live resource
// lookups or lose attribution when the actor belongs to the system tenant.
func mapAuditActor(actor *privatev1.AuditActor) *publicv1.AuditActor {
	if actor == nil {
		return nil
	}
	result := &publicv1.AuditActor{}
	if user := actor.GetUser(); user != nil {
		result.SetUser(&publicv1.UserReference{
			Id:      user.GetId(),
			Name:    user.GetName(),
			Project: user.GetProject(),
			Tenant:  user.GetTenant(),
		})
	} else if account := actor.GetServiceAccount(); account != nil {
		result.SetServiceAccount(&publicv1.ServiceAccountReference{
			Id:     account.GetId(),
			Name:   account.GetName(),
			Tenant: account.GetTenant(),
		})
	} else if details := actor.GetOnBehalf(); details != nil {
		result.SetOnBehalf(publicv1.AuditOnBehalf_builder{
			Issuer: details.GetIssuer(), Subject: details.GetSubject(), Username: details.GetUsername(),
			TargetTenant: details.GetTargetTenant(), EffectiveAccountId: details.GetEffectiveAccountId(),
		}.Build())
	} else if actor.HasCategory() {
		result.SetCategory(actor.GetCategory())
	}
	return result
}
