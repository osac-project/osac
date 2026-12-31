/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type PrivateDocumentsServerBuilder struct {
	logger              *slog.Logger
	attributionLogic    auth.AttributionLogic
	tenancyLogic        auth.TenancyLogic
	evaluator           auth.AuthorizationEvaluator
	notificationsIssuer string
	metricsRegisterer   prometheus.Registerer
	filterDesc          protoreflect.MessageDescriptor
}

var _ privatev1.DocumentsServer = (*PrivateDocumentsServer)(nil)

type PrivateDocumentsServer struct {
	privatev1.UnimplementedDocumentsServer
	generic *GenericServer[*privatev1.Document]
	owners  *documentOwnerRegistry
}

func NewPrivateDocumentsServer() *PrivateDocumentsServerBuilder {
	return &PrivateDocumentsServerBuilder{}
}

func (b *PrivateDocumentsServerBuilder) SetLogger(value *slog.Logger) *PrivateDocumentsServerBuilder {
	b.logger = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetAttributionLogic(value auth.AttributionLogic) *PrivateDocumentsServerBuilder {
	b.attributionLogic = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetTenancyLogic(value auth.TenancyLogic) *PrivateDocumentsServerBuilder {
	b.tenancyLogic = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetEvaluator(value auth.AuthorizationEvaluator) *PrivateDocumentsServerBuilder {
	b.evaluator = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetNotificationsIssuer(value string) *PrivateDocumentsServerBuilder {
	b.notificationsIssuer = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetMetricsRegisterer(value prometheus.Registerer) *PrivateDocumentsServerBuilder {
	b.metricsRegisterer = value
	return b
}

func (b *PrivateDocumentsServerBuilder) SetFilterDesc(value protoreflect.MessageDescriptor) *PrivateDocumentsServerBuilder {
	b.filterDesc = value
	return b
}

func (b *PrivateDocumentsServerBuilder) Build() (*PrivateDocumentsServer, error) {
	if b.logger == nil {
		return nil, errors.New("logger is mandatory")
	}
	if b.tenancyLogic == nil {
		return nil, errors.New("tenancy logic is mandatory")
	}
	if b.evaluator == nil {
		return nil, errors.New("authorization evaluator is mandatory")
	}
	owners, err := newDocumentOwnerRegistry(
		b.logger, b.tenancyLogic, b.evaluator, b.metricsRegisterer, b.notificationsIssuer,
	)
	if err != nil {
		return nil, err
	}

	generic, err := NewGenericServer[*privatev1.Document]().
		SetLogger(b.logger).
		SetService(privatev1.Documents_ServiceDesc.ServiceName).
		SetAttributionLogic(b.attributionLogic).
		SetTenancyLogic(b.tenancyLogic).
		AddAllowedTenants(auth.SystemTenant, auth.SharedTenant).
		SetMetricsRegisterer(b.metricsRegisterer).
		SetFilterDesc(b.filterDesc).
		Build()
	if err != nil {
		return nil, err
	}

	return &PrivateDocumentsServer{generic: generic, owners: owners}, nil
}

func prepareDocumentCreateObject(
	object *privatev1.Document, owner *documentOwnerMetadata,
) error {
	metadata := object.GetMetadata()
	if metadata == nil {
		return grpcstatus.Error(grpccodes.InvalidArgument, "metadata is required")
	}
	if metadata.GetTenant() != "" && metadata.GetTenant() != owner.Tenant {
		return grpcstatus.Error(grpccodes.InvalidArgument, "document tenant must match owner tenant")
	}
	if metadata.GetProject() != "" && metadata.GetProject() != owner.Project {
		return grpcstatus.Error(grpccodes.InvalidArgument, "document project must match owner project")
	}
	metadata.SetTenant(owner.Tenant)
	metadata.SetProject(owner.Project)

	canonicalOwner := proto.Clone(object.GetSpec().GetOwner()).(*privatev1.DocumentOwner)
	oneof, err := documentOwnerOneof(canonicalOwner)
	if err != nil {
		return err
	}
	ownerReflect := canonicalOwner.ProtoReflect()
	branchField := oneof.Fields().ByName(owner.Branch)
	if branchField == nil {
		return grpcstatus.Error(grpccodes.Internal, "document owner shape is invalid")
	}
	branch := ownerReflect.Mutable(branchField).Message()
	idField, nameField, err := documentOwnerBranchFields(branch.Descriptor())
	if err != nil {
		return err
	}
	branch.Set(idField, protoreflect.ValueOfString(owner.ID))
	branch.Set(nameField, protoreflect.ValueOfString(owner.Name))
	object.GetSpec().SetOwner(canonicalOwner)
	return nil
}

func (s *PrivateDocumentsServer) List(ctx context.Context,
	request *privatev1.DocumentsListRequest) (*privatev1.DocumentsListResponse, error) {
	var response *privatev1.DocumentsListResponse
	err := s.generic.ListWithPostFilter(ctx, request, &response, s.owners.readableDocumentIDs)
	return response, err
}

func (s *PrivateDocumentsServer) Get(ctx context.Context,
	request *privatev1.DocumentsGetRequest) (*privatev1.DocumentsGetResponse, error) {
	var response *privatev1.DocumentsGetResponse
	err := s.generic.Get(ctx, request, &response)
	if err != nil {
		return nil, err
	}
	visible, err := s.owners.readableDocuments(ctx, []*privatev1.Document{response.GetObject()})
	if err != nil {
		return nil, err
	}
	if len(visible) == 0 {
		return nil, grpcstatus.Errorf(
			grpccodes.NotFound,
			"document with identifier '%s' not found",
			request.GetId(),
		)
	}
	return response, nil
}

func (s *PrivateDocumentsServer) Create(ctx context.Context,
	request *privatev1.DocumentsCreateRequest) (*privatev1.DocumentsCreateResponse, error) {
	object := request.GetObject()
	if object == nil || object.GetSpec() == nil {
		return nil, grpcstatus.Error(grpccodes.InvalidArgument, "spec is required")
	}

	owner, err := s.owners.authorizeCreateOwner(ctx, object.GetSpec().GetOwner())
	if err != nil {
		return nil, err
	}
	if err := prepareDocumentCreateObject(object, owner); err != nil {
		return nil, err
	}

	var response *privatev1.DocumentsCreateResponse
	err = s.generic.CreateWithAfterCreate(
		ctx,
		request,
		&response,
		prepareDocumentCandidate,
		func(ctx context.Context, created *privatev1.Document) error {
			return s.owners.linkOwner(ctx, created.GetSpec().GetOwner(), created.GetId())
		},
	)
	return response, err
}

func (s *PrivateDocumentsServer) Update(ctx context.Context,
	request *privatev1.DocumentsUpdateRequest) (*privatev1.DocumentsUpdateResponse, error) {
	var response *privatev1.DocumentsUpdateResponse
	if err := normalizeDocumentUpdateRequest(request); err != nil {
		return nil, err
	}
	err := s.generic.UpdateWithCandidatePreparation(ctx, request, &response,
		func(ctx context.Context, current, candidate *privatev1.Document) error {
			if current == nil || current.GetSpec() == nil || current.GetSpec().GetOwner() == nil {
				return grpcstatus.Error(grpccodes.Internal, "stored document owner is required")
			}
			if _, err := s.owners.authorizeStoredOwnerUpdate(
				ctx, current.GetSpec().GetOwner(), current.GetId(),
			); err != nil {
				return err
			}
			if candidate.GetSpec() != nil {
				candidate.GetSpec().SetOwner(
					proto.Clone(current.GetSpec().GetOwner()).(*privatev1.DocumentOwner),
				)
			}
			return prepareDocumentCandidate(ctx, current, candidate)
		},
	)
	if err != nil {
		return nil, err
	}
	updated := response.GetObject()
	if updated.GetMetadata().HasDeletionTimestamp() && len(updated.GetMetadata().GetFinalizers()) == 0 {
		if err := s.owners.unlinkOwner(ctx, updated.GetSpec().GetOwner(), updated.GetId()); err != nil {
			return nil, err
		}
	}
	return response, nil
}

func (s *PrivateDocumentsServer) Delete(ctx context.Context,
	request *privatev1.DocumentsDeleteRequest) (*privatev1.DocumentsDeleteResponse, error) {
	var response *privatev1.DocumentsDeleteResponse
	err := s.generic.DeleteWithHooks(ctx, request, &response,
		func(ctx context.Context, current *privatev1.Document) error {
			if current.GetSpec() == nil || current.GetSpec().GetOwner() == nil {
				return grpcstatus.Error(grpccodes.Internal, "stored document owner is required")
			}
			_, err := s.owners.authorizeStoredOwnerUpdate(
				ctx, current.GetSpec().GetOwner(), current.GetId(),
			)
			return err
		},
		func(ctx context.Context, deleted *privatev1.Document) error {
			if len(deleted.GetMetadata().GetFinalizers()) > 0 {
				return nil
			}
			return s.owners.unlinkOwner(ctx, deleted.GetSpec().GetOwner(), deleted.GetId())
		},
	)
	return response, err
}

func (s *PrivateDocumentsServer) Signal(ctx context.Context,
	request *privatev1.DocumentsSignalRequest) (*privatev1.DocumentsSignalResponse, error) {
	return nil, grpcstatus.Error(grpccodes.Unimplemented, "documents do not support signal")
}
