/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "may not use this file except in compliance with
the License. You may obtain a copy of the License at

   http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on
an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

type documentOwnerObject interface {
	dao.Object
	GetMetadata() *privatev1.Metadata
	SetMetadata(*privatev1.Metadata)
}

type documentOwnerMetadata struct {
	Object         documentOwnerObject
	Branch         protoreflect.Name
	ID             string
	Tenant         string
	Name           string
	Project        string
	Description    string
	HasDescription bool
	ReadMethods    []string
	UpdateMethods  []string
}

type documentOwnerDescriptor struct {
	Branch           protoreflect.Name
	ReadMethods      []string
	UpdateMethods    []string
	GetVisibleLocked func(context.Context, string) (*documentOwnerMetadata, error)
	GetLocked        func(context.Context, string) (*documentOwnerMetadata, error)
	ListVisible      func(context.Context, []string) (map[string]*documentOwnerMetadata, error)
	AuthorizeRead    func(context.Context, *documentOwnerMetadata) error
	AuthorizeUpdate  func(context.Context, *documentOwnerMetadata) error
	SetDescription   func(context.Context, string, string) error
	ClearDescription func(context.Context, string) error
}

type documentOwnerRegistry struct {
	logger    *slog.Logger
	tenancy   auth.TenancyLogic
	evaluator auth.AuthorizationEvaluator
	branches  map[protoreflect.Name]documentOwnerDescriptor
}

func newDocumentOwnerMetadata(
	object documentOwnerObject,
	branch protoreflect.Name,
	readMethods, updateMethods []string,
) *documentOwnerMetadata {
	metadata := object.GetMetadata()
	result := &documentOwnerMetadata{
		Object:        object,
		Branch:        branch,
		ID:            object.GetId(),
		ReadMethods:   readMethods,
		UpdateMethods: updateMethods,
	}
	if metadata != nil {
		result.Tenant = metadata.GetTenant()
		result.Name = metadata.GetName()
		result.Project = metadata.GetProject()
		result.Description = metadata.GetDescription()
		result.HasDescription = metadata.HasDescription()
	}
	return result
}

func documentOwnerOneof(owner *privatev1.DocumentOwner) (protoreflect.OneofDescriptor, error) {
	if owner == nil {
		return nil, grpcstatus.Error(codes.InvalidArgument, "exactly one document owner branch is required")
	}
	oneof := owner.ProtoReflect().Descriptor().Oneofs().ByName("object")
	if oneof == nil {
		return nil, grpcstatus.Error(codes.Internal, "document owner shape is invalid")
	}
	return oneof, nil
}

func documentOwnerBranchFields(
	branch protoreflect.MessageDescriptor,
) (protoreflect.FieldDescriptor, protoreflect.FieldDescriptor, error) {
	idField := branch.Fields().ByName("id")
	nameField := branch.Fields().ByName("name")
	if idField == nil || nameField == nil {
		return nil, nil, grpcstatus.Error(codes.Internal, "document owner shape is invalid")
	}
	return idField, nameField, nil
}

func documentOwnerBranchAndID(owner *privatev1.DocumentOwner) (protoreflect.Name, string, error) {
	oneof, err := documentOwnerOneof(owner)
	if err != nil {
		return "", "", err
	}
	ownerReflect := owner.ProtoReflect()
	for i := 0; i < oneof.Fields().Len(); i++ {
		field := oneof.Fields().Get(i)
		if !ownerReflect.Has(field) {
			continue
		}
		branch := field.Message()
		if branch == nil {
			return "", "", grpcstatus.Error(codes.Internal, "document owner shape is invalid")
		}
		idField, _, err := documentOwnerBranchFields(branch)
		if err != nil {
			return "", "", err
		}
		id := ownerReflect.Get(field).Message().Get(idField).String()
		if id == "" {
			return "", "", grpcstatus.Error(codes.InvalidArgument, "document owner identifier is required")
		}
		return field.Name(), id, nil
	}
	return "", "", grpcstatus.Error(codes.InvalidArgument, "exactly one document owner branch is required")
}

func documentOwnerDescriptorFor(
	registry *documentOwnerRegistry,
	owner *privatev1.DocumentOwner,
) (documentOwnerDescriptor, string, error) {
	branch, id, err := documentOwnerBranchAndID(owner)
	if err != nil {
		return documentOwnerDescriptor{}, "", err
	}
	descriptor, ok := registry.branches[branch]
	if !ok {
		return documentOwnerDescriptor{}, "", grpcstatus.Errorf(
			codes.Internal,
			"document owner branch %q is not registered",
			branch,
		)
	}
	return descriptor, id, nil
}

func documentOwnerIdentity(
	ctx context.Context, metadata *documentOwnerMetadata,
) (*auth.AuthContext, error) {
	token := auth.TokenFromContext(ctx)
	if token == nil {
		return nil, grpcstatus.Error(codes.Unauthenticated, "authentication is required")
	}
	identity, err := auth.ExtractAuthContext(token)
	if err != nil {
		return nil, grpcstatus.Error(codes.Internal, "failed to process document owner authorization")
	}
	identity.ID = metadata.ID
	identity.Tenant = metadata.Tenant
	identity.Project = metadata.Project
	identity.Name = metadata.Name
	if metadata.Branch == "project" {
		identity.Name = auth.NormalizeProjectNameForAuthorization(metadata.Name)
	}
	return identity, nil
}

type documentOwnerSubjectResolver interface {
	ResolveSubject(context.Context, *auth.AuthContext, string) (*auth.Subject, error)
}

func (r *documentOwnerRegistry) authorize(
	ctx context.Context, metadata *documentOwnerMetadata, methods []string,
) (*auth.AuthzDecision, error) {
	if r.evaluator == nil {
		return nil, grpcstatus.Error(codes.Internal, "document owner evaluator is not configured")
	}
	identity, err := documentOwnerIdentity(ctx, metadata)
	if err != nil {
		return nil, err
	}
	resolver, canResolveSubject := r.evaluator.(documentOwnerSubjectResolver)
	for _, method := range methods {
		evaluationCtx := ctx
		if canResolveSubject {
			subject, err := resolver.ResolveSubject(ctx, identity, method)
			if err != nil {
				return nil, grpcstatus.Error(
					codes.Internal,
					"failed to resolve document owner authorization subject",
				)
			}
			evaluationCtx = auth.ContextWithSubject(ctx, subject)
		}
		decision, err := r.evaluator.Evaluate(evaluationCtx, identity, method)
		if err != nil {
			return nil, grpcstatus.Error(codes.Internal, "failed to evaluate document owner authorization")
		}
		if decision != nil && decision.Allowed && ownerInDecisionScope(metadata, decision) {
			return decision, nil
		}
	}
	return nil, grpcstatus.Error(codes.PermissionDenied, "permission denied")
}

func ownerInDecisionScope(metadata *documentOwnerMetadata, decision *auth.AuthzDecision) bool {
	if metadata == nil || decision == nil {
		return false
	}
	if slices.Contains(decision.SubjectTenants, "*") {
		return true
	}
	switch metadata.Tenant {
	case auth.SharedTenant:
		return true
	case auth.SystemTenant:
		return decision.PlatformScoped || slices.Contains(decision.SubjectTenants, auth.SystemTenant)
	default:
		return slices.Contains(decision.SubjectTenants, metadata.Tenant)
	}
}

func (r *documentOwnerRegistry) authorizedOwner(
	ctx context.Context, owner *privatev1.DocumentOwner,
) (*documentOwnerMetadata, error) {
	descriptor, id, err := documentOwnerDescriptorFor(r, owner)
	if err != nil {
		return nil, err
	}
	candidate, err := descriptor.GetVisibleLocked(ctx, id)
	if err != nil {
		return nil, err
	}
	decision, err := r.authorize(ctx, candidate, candidate.UpdateMethods)
	if err != nil {
		return nil, err
	}
	scopedCtx := auth.ContextWithAuthorizationDecision(ctx, decision)
	metadata, err := descriptor.GetVisibleLocked(scopedCtx, id)
	if err != nil {
		return nil, err
	}
	if descriptor.AuthorizeUpdate == nil {
		return nil, grpcstatus.Error(
			codes.Internal,
			"document owner update policy is not configured",
		)
	}
	if err := descriptor.AuthorizeUpdate(ctx, metadata); err != nil {
		return nil, err
	}
	return metadata, nil
}

func (r *documentOwnerRegistry) authorizeCreateOwner(
	ctx context.Context, owner *privatev1.DocumentOwner,
) (*documentOwnerMetadata, error) {
	metadata, err := r.authorizedOwner(ctx, owner)
	if err != nil {
		return nil, err
	}
	if metadata.HasDescription {
		return nil, grpcstatus.Error(codes.AlreadyExists, "owner already has a document")
	}
	return metadata, nil
}

func (r *documentOwnerRegistry) authorizeStoredOwnerUpdate(
	ctx context.Context, owner *privatev1.DocumentOwner, documentID string,
) (*documentOwnerMetadata, error) {
	metadata, err := r.authorizedOwner(ctx, owner)
	if err != nil {
		return nil, err
	}
	if !metadata.HasDescription || metadata.Description != documentID {
		return nil, grpcstatus.Error(codes.FailedPrecondition, "owner document link is inconsistent")
	}
	return metadata, nil
}

func documentOwnerFromJSON(data []byte) (*privatev1.DocumentOwner, error) {
	var payload struct {
		Spec json.RawMessage `json:"spec"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, grpcstatus.Error(codes.Internal, "stored document owner is invalid")
	}
	var spec struct {
		Owner json.RawMessage `json:"owner"`
	}
	if err := json.Unmarshal(payload.Spec, &spec); err != nil {
		return nil, grpcstatus.Error(codes.Internal, "stored document owner is invalid")
	}
	if len(spec.Owner) == 0 {
		return nil, grpcstatus.Error(codes.Internal, "stored document owner is invalid")
	}
	owner := &privatev1.DocumentOwner{}
	if err := protojson.Unmarshal(spec.Owner, owner); err != nil {
		return nil, grpcstatus.Error(codes.Internal, "stored document owner is invalid")
	}
	return owner, nil
}

func storedDocumentOwner(owner *privatev1.DocumentOwner) (protoreflect.Name, string, error) {
	branch, id, err := documentOwnerBranchAndID(owner)
	if err != nil {
		return "", "", grpcstatus.Error(codes.Internal, "stored document owner is invalid")
	}
	return branch, id, nil
}

type documentOwnerCandidate struct {
	documentID string
	branch     protoreflect.Name
	ownerID    string
}

func (r *documentOwnerRegistry) readableCandidates(
	ctx context.Context, candidates []documentOwnerCandidate,
) ([]bool, error) {
	branchIndexes := make(map[protoreflect.Name][]int, len(candidates))
	for i, candidate := range candidates {
		branchIndexes[candidate.branch] = append(branchIndexes[candidate.branch], i)
	}

	visibleByBranch := make(
		map[protoreflect.Name]map[string]*documentOwnerMetadata,
		len(branchIndexes),
	)
	for branch, indexes := range branchIndexes {
		descriptor, ok := r.branches[branch]
		if !ok {
			return nil, grpcstatus.Errorf(
				codes.Internal,
				"document owner branch %q is not registered",
				branch,
			)
		}
		ids := make([]string, 0, len(indexes))
		for _, index := range indexes {
			ids = append(ids, candidates[index].ownerID)
		}
		visible, err := descriptor.ListVisible(ctx, ids)
		if err != nil {
			return nil, err
		}
		visibleByBranch[branch] = visible
	}

	authorized := make(map[*documentOwnerMetadata]bool)
	allowed := make([]bool, len(candidates))
	for i, candidate := range candidates {
		descriptor, ok := r.branches[candidate.branch]
		if !ok {
			return nil, grpcstatus.Errorf(
				codes.Internal,
				"document owner branch %q is not registered",
				candidate.branch,
			)
		}
		metadata, visible := visibleByBranch[candidate.branch][candidate.ownerID]
		if !visible ||
			!metadata.HasDescription ||
			metadata.Description != candidate.documentID {
			continue
		}
		if result, seen := authorized[metadata]; seen {
			allowed[i] = result
			continue
		}
		decision, err := r.authorize(ctx, metadata, metadata.ReadMethods)
		if err != nil {
			switch grpcstatus.Code(err) {
			case codes.PermissionDenied, codes.Unauthenticated:
				authorized[metadata] = false
			default:
				return nil, err
			}
		} else {
			result := ownerInDecisionScope(metadata, decision)
			if result {
				if descriptor.AuthorizeRead == nil {
					return nil, grpcstatus.Error(
						codes.Internal,
						"document owner read policy is not configured",
					)
				}
				if err := descriptor.AuthorizeRead(ctx, metadata); err != nil {
					switch grpcstatus.Code(err) {
					case codes.PermissionDenied, codes.Unauthenticated:
						result = false
					default:
						return nil, err
					}
				}
			}
			authorized[metadata] = result
		}
		allowed[i] = authorized[metadata]
	}
	return allowed, nil
}

func (r *documentOwnerRegistry) readableDocuments(
	ctx context.Context, documents []*privatev1.Document,
) ([]*privatev1.Document, error) {
	candidates := make([]documentOwnerCandidate, 0, len(documents))
	for _, document := range documents {
		branch, ownerID, err := storedDocumentOwner(document.GetSpec().GetOwner())
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, documentOwnerCandidate{
			documentID: document.GetId(),
			branch:     branch,
			ownerID:    ownerID,
		})
	}

	allowed, err := r.readableCandidates(ctx, candidates)
	if err != nil {
		return nil, err
	}
	result := make([]*privatev1.Document, 0, len(documents))
	for i, document := range documents {
		if allowed[i] {
			result = append(result, document)
		}
	}
	return result, nil
}

func (r *documentOwnerRegistry) readableDocumentIDs(
	ctx context.Context, keys []dao.ListKey,
) ([]string, error) {
	candidates := make([]documentOwnerCandidate, 0, len(keys))
	for _, key := range keys {
		owner, err := documentOwnerFromJSON(key.GetData())
		if err != nil {
			return nil, err
		}
		branch, ownerID, err := storedDocumentOwner(owner)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, documentOwnerCandidate{
			documentID: key.GetID(),
			branch:     branch,
			ownerID:    ownerID,
		})
	}

	allowed, err := r.readableCandidates(ctx, candidates)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(keys))
	for i, key := range keys {
		if allowed[i] {
			result = append(result, key.GetID())
		}
	}
	return result, nil
}

func (r *documentOwnerRegistry) linkOwner(
	ctx context.Context, owner *privatev1.DocumentOwner, documentID string,
) error {
	descriptor, id, err := documentOwnerDescriptorFor(r, owner)
	if err != nil {
		return err
	}
	metadata, err := descriptor.GetLocked(ctx, id)
	if err != nil {
		return err
	}
	if metadata.HasDescription {
		return grpcstatus.Error(codes.FailedPrecondition, "owner already has a document")
	}
	return descriptor.SetDescription(ctx, id, documentID)
}

func (r *documentOwnerRegistry) unlinkOwner(
	ctx context.Context, owner *privatev1.DocumentOwner, documentID string,
) error {
	descriptor, id, err := documentOwnerDescriptorFor(r, owner)
	if err != nil {
		return err
	}
	metadata, err := descriptor.GetLocked(ctx, id)
	if err != nil {
		return err
	}
	if !metadata.HasDescription || metadata.Description != documentID {
		return grpcstatus.Error(codes.FailedPrecondition, "owner document link is inconsistent")
	}
	return descriptor.ClearDescription(ctx, id)
}
