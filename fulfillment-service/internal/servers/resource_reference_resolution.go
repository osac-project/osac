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

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

// referenceScope identifies where a name is looked up. A local reference must also belong to
// this exact tenant and project; a full reference may select another tenant or project.
type referenceScope struct {
	tenant  string
	project string
}

// referenceResource is a persisted DAO object whose metadata supplies dependency ownership.
type referenceResource interface {
	dao.Object
	GetMetadata() *privatev1.Metadata
}

// resourceReference provides mutable ID/name identity for local and full resource references.
type resourceReference interface {
	GetId() string
	GetName() string
	SetId(string)
	SetName(string)
}

// fullResourceReference adds tenant and project selectors to resource identity.
type fullResourceReference interface {
	resourceReference
	GetTenant() string
	GetProject() string
	SetTenant(string)
	SetProject(string)
}

// legacyResourceReference is implemented by reference types that still declare shared.
type legacyResourceReference interface {
	GetShared() bool
	SetShared(bool)
}

func usesLegacySharedSelector(ref resourceReference) bool {
	legacy, ok := ref.(legacyResourceReference)
	return ok && legacy.GetShared()
}

func canonicalizeResourceReference(reference resourceReference, object referenceResource) {
	reference.SetId(object.GetId())
	reference.SetName(object.GetMetadata().GetName())
	if fullReference, ok := reference.(fullResourceReference); ok {
		fullReference.SetProject(object.GetMetadata().GetProject())
		fullReference.SetTenant(object.GetMetadata().GetTenant())
		if legacy, ok := reference.(legacyResourceReference); ok {
			legacy.SetShared(object.GetMetadata().GetTenant() == auth.SharedTenant)
		}
	}
}

func validateImmutableReferenceIdentity[T interface {
	fullResourceReference
	proto.Message
}](current, candidate T, path, label string, allowMissingID bool) error {
	identityChanged := candidate.GetId() != current.GetId()
	if allowMissingID && candidate.GetId() == "" {
		identityChanged = candidate.GetName() != current.GetName()
	}
	if !current.ProtoReflect().IsValid() || !candidate.ProtoReflect().IsValid() ||
		identityChanged ||
		(candidate.GetName() != "" && candidate.GetName() != current.GetName()) ||
		(candidate.GetTenant() != "" && current.GetTenant() != "" && candidate.GetTenant() != current.GetTenant()) ||
		(candidate.GetProject() != "" && candidate.GetProject() != current.GetProject()) ||
		(usesLegacySharedSelector(candidate) && !usesLegacySharedSelector(current)) {
		return grpcstatus.Errorf(grpccodes.InvalidArgument,
			"cannot change %s from '%s' to '%s': %s is immutable",
			path, refKey(current), refKey(candidate), label)
	}
	return nil
}

type referenceGetFunc[O dao.Object] func(context.Context, *dao.GenericDAO[O], string) (O, error)

// catalogItemScope uses the tenant and project assigned to the Catalog Item being saved. Policy
// resolvers use this as their starting scope; full references can select another project or the
// shared tenant. Missing metadata produces an empty scope.
func catalogItemScope(item catalogItem) referenceScope {
	metadata := item.GetMetadata()
	if metadata == nil {
		return referenceScope{}
	}
	return referenceScope{tenant: metadata.GetTenant(), project: metadata.GetProject()}
}

// resolveAndCanonicalizeReference loads the referenced object and fills the reference with
// its stored ID and name. Full references also receive the stored tenant and project.
// Legacy references also receive the shared selector.
// Deleted targets are rejected; readiness and other resource-specific checks belong to the caller.
//
// Parameters:
//   - ctx carries the caller's authorization and the current database transaction.
//   - resourceDao reads the referenced resource type and enforces caller visibility.
//   - ownerMetadata is the assigned metadata of the object containing the reference.
//     It supplies the default tenant/project; local references must match both exactly.
//   - reference is modified only after lookup, ownership, and deletion checks succeed.
//     Full references can select the shared tenant or another project when looking up a name.
//   - kind is a human-readable resource name for errors, for example "disk image".
//   - notFoundCode is the gRPC code to return when no target exists in the allowed scope.
func resolveAndCanonicalizeReference[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerMetadata *privatev1.Metadata,
	reference resourceReference,
	kind string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveAndCanonicalizeReferenceWithGet(ctx, resourceDao, ownerMetadata, reference, kind, notFoundCode, getReferenceResource[O])
}

// resolveAndCanonicalizeLockedReference resolves and fills a reference while holding an
// exclusive lock on the target through the request transaction. Catalog Item creation and
// authoring use this when the target must remain stable until their changes are saved.
func resolveAndCanonicalizeLockedReference[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerMetadata *privatev1.Metadata,
	reference resourceReference,
	kind string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveAndCanonicalizeReferenceWithGet(ctx, resourceDao, ownerMetadata, reference, kind, notFoundCode, getLockedReferenceResource[O])
}

func resolveAndCanonicalizeReferenceWithGet[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerMetadata *privatev1.Metadata,
	reference resourceReference,
	kind string,
	notFoundCode grpccodes.Code,
	get referenceGetFunc[O],
) (O, error) {
	var zero O
	if ownerMetadata == nil {
		return zero, grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"cannot resolve %s reference without owner metadata", kind,
		)
	}

	ownerScope := referenceScope{tenant: ownerMetadata.GetTenant(), project: ownerMetadata.GetProject()}
	var object O
	var err error
	if fullReference, ok := reference.(fullResourceReference); ok {
		object, err = resolveFullResourceReferenceWithGet(
			ctx, resourceDao, ownerScope, fullReference, kind, "", notFoundCode, get,
		)
	} else {
		object, err = resolveResourceInScopeWithGet(
			ctx, resourceDao, ownerScope, reference.GetId(), reference.GetName(), kind, "", notFoundCode, get,
		)
	}
	if err != nil {
		return object, err
	}
	if err := validateResourceNotDeleted(kind, object.GetId(), "", object.GetMetadata()); err != nil {
		return object, err
	}

	canonicalizeResourceReference(reference, object)
	return object, nil
}

// resolveFullResourceReference loads a full reference without modifying it. An explicit tenant
// selects the target tenant for both ID and name lookups. With an omitted tenant, the legacy
// shared selector retains its previous behavior. A supplied name must match an ID lookup.
// The caller checks deletion/readiness and copies stored values into the reference if needed.
//
// For an owner in acme/apps, {name: "vm-base", tenant: "shared", project: "templates"}
// selects shared/templates. During the compatibility period, {name: "vm-base", shared: true,
// project: "templates"} selects the same scope.
//
// Parameters:
//   - ctx carries caller authorization and the database transaction; resourceDao enforces visibility.
//   - ownerScope is the tenant/project of the object containing reference.
//   - reference supplies an ID, a name, or both, plus optional name-lookup selectors.
//   - kind labels the target type in errors; source is an optional error suffix such as
//     " in fields.version". source does not affect which object is selected.
//   - notFoundCode is the gRPC code used for a missing target.
func resolveFullResourceReference[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerScope referenceScope,
	reference fullResourceReference,
	kind string,
	source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveFullResourceReferenceWithGet(ctx, resourceDao, ownerScope, reference, kind, source, notFoundCode, getReferenceResource[O])
}

// resolveLockedFullResourceReference has the same scope rules as
// resolveFullResourceReference and holds an exclusive lock on the target until the
// request transaction ends. Catalog Item authoring uses it for protected dependencies.
func resolveLockedFullResourceReference[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerScope referenceScope,
	reference fullResourceReference,
	kind string,
	source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveFullResourceReferenceWithGet(ctx, resourceDao, ownerScope, reference, kind, source, notFoundCode, getLockedReferenceResource[O])
}

// resolveLockedCatalogItemReference resolves a Catalog Item dependency while holding an
// exclusive lock. Tenant Catalog Items may depend on resources in their own tenant or the
// shared tenant; shared Catalog Items may depend only on shared resources.
func resolveLockedCatalogItemReference[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerScope referenceScope,
	reference fullResourceReference,
	kind string,
	source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveCatalogItemReferenceWithGet(ctx, resourceDao, ownerScope, reference, kind, source, notFoundCode, getLockedReferenceResource[O])
}

// resolveCatalogItemReferenceWithGet keeps the Catalog Item tenant rules for
// dependencies that use either shared or exclusive locks.
func resolveCatalogItemReferenceWithGet[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerScope referenceScope,
	reference fullResourceReference,
	kind string,
	source string,
	notFoundCode grpccodes.Code,
	get referenceGetFunc[O],
) (O, error) {
	resolved, err := resolveFullResourceReferenceWithGet(ctx, resourceDao, ownerScope, reference, kind, source, notFoundCode, get)
	if err != nil {
		return resolved, err
	}
	if err := validateCatalogItemDependencyTenant(ownerScope, resolved.GetMetadata(), kind, source); err != nil {
		var zero O
		return zero, err
	}
	return resolved, nil
}

func validateCatalogItemDependencyTenant(ownerScope referenceScope, target *privatev1.Metadata, kind, source string) error {
	tenant := target.GetTenant()
	if tenant == ownerScope.tenant || tenant == auth.SharedTenant {
		return nil
	}
	return grpcstatus.Errorf(
		grpccodes.InvalidArgument,
		"%s reference%s must belong to the Catalog Item's tenant or the shared tenant",
		kind, source,
	)
}

func resolveFullResourceReferenceWithGet[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	ownerScope referenceScope,
	reference fullResourceReference,
	kind string,
	source string,
	notFoundCode grpccodes.Code,
	get referenceGetFunc[O],
) (O, error) {
	scope, err := selectedReferenceScope(
		ownerScope, reference.GetTenant(), usesLegacySharedSelector(reference), reference.GetProject(),
	)
	if err != nil {
		var zero O
		return zero, err
	}

	// Legacy ID lookups may also resolve a shared target when tenant is omitted.
	// Tenant-only references must resolve within the selected or owning tenant.
	tenant := reference.GetTenant()
	if _, legacy := reference.(legacyResourceReference); !legacy {
		tenant = scope.tenant
	}

	if reference.GetId() == "" {
		object, err := resolveResourceInScopeWithGet(
			ctx, resourceDao, scope, "", reference.GetName(), kind, source, notFoundCode, get,
		)
		if err == nil {
			err = validateDependencyOwnerScope(
				ownerScope, object.GetMetadata(), tenant, kind, source,
			)
		}
		return object, err
	}

	identifier := referenceIdentifier(reference.GetId(), reference.GetName())
	object, err := get(ctx, resourceDao, reference.GetId())
	if err != nil {
		return object, resourceLookupError(err, kind, identifier, source, notFoundCode)
	}
	metadata := object.GetMetadata()
	if metadata == nil {
		var zero O
		return zero, grpcstatus.Errorf(grpccodes.Internal, "resolved %s '%s' has no metadata", kind, identifier)
	}
	if reference.GetName() != "" && metadata.GetName() != reference.GetName() {
		var zero O
		return zero, grpcstatus.Errorf(
			grpccodes.InvalidArgument,
			"%s reference%s: id and name do not refer to the same resource",
			kind, source,
		)
	}
	if err := validateDependencyOwnerScope(ownerScope, metadata, tenant, kind, source); err != nil {
		var zero O
		return zero, err
	}
	return object, nil
}

// resolveResourceInScope loads an object in exactly one tenant/project without changing
// the caller's reference. For example, a subnet in acme/apps cannot resolve to a same-named
// subnet in acme/test, even when the caller can see both. This applies to IDs as well as names.
// The caller checks deletion/readiness and copies stored values into the reference if needed.
//
// Parameters:
//   - ctx carries caller authorization and the database transaction; resourceDao enforces visibility.
//   - scope is the required tenant/project. An empty project means no project.
//   - id selects the object directly. If it is empty, name is resolved within scope first.
//     At least one is required; when both are supplied, the stored name must match.
//   - kind labels the target type in errors, for example "subnet".
//   - source adds context to errors, for example " in fields.network_attachments"; it may be empty.
//   - notFoundCode is returned when the target is missing, invisible, or outside scope.
func resolveResourceInScope[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	scope referenceScope,
	id, name, kind, source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveResourceInScopeWithGet(ctx, resourceDao, scope, id, name, kind, source, notFoundCode, getReferenceResource[O])
}

// resolveLockedResourceInScope follows the same scope rules as resolveResourceInScope
// and holds an exclusive lock on the target until the request transaction ends.
func resolveLockedResourceInScope[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	scope referenceScope,
	id, name, kind, source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveResourceInScopeWithGet(ctx, resourceDao, scope, id, name, kind, source, notFoundCode, getLockedReferenceResource[O])
}

// resolveLockedPlatformResource resolves a reference to a platform-scoped resource, i.e. one that
// always lives in the shared tenant. The shared scope is fixed here so callers cannot accidentally
// resolve a platform resource in a tenant scope. Like resolveLockedResourceInScope it holds an
// exclusive lock on the target until the request transaction ends.
func resolveLockedPlatformResource[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	id, name, kind, source string,
	notFoundCode grpccodes.Code,
) (O, error) {
	return resolveLockedResourceInScope(ctx, resourceDao, referenceScope{tenant: auth.SharedTenant}, id, name, kind, source, notFoundCode)
}

func resolveResourceInScopeWithGet[O referenceResource](
	ctx context.Context,
	resourceDao *dao.GenericDAO[O],
	scope referenceScope,
	id, name, kind, source string,
	notFoundCode grpccodes.Code,
	get referenceGetFunc[O],
) (O, error) {
	var zero O
	if id == "" && name == "" {
		return zero, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s reference%s must specify id or name", kind, source)
	}
	identifier := referenceIdentifier(id, name)

	// Names are only unique within a scope. Resolve the name to an ID before loading
	// the object; a caller-supplied ID needs no preliminary lookup.
	resolvedID := id
	if resolvedID == "" {
		lookup := references.NewScopedDAOLookupFunc(resourceDao)
		resolved, err := lookup(ctx, scope.tenant, scope.project, "", name)
		if err != nil {
			return zero, resourceLookupError(err, kind, identifier, source, notFoundCode)
		}
		resolvedID = resolved.ID
	}

	// Load the actual object. The caller chose an ordinary or locked read.
	object, err := get(ctx, resourceDao, resolvedID)
	if err != nil {
		return zero, resourceLookupError(err, kind, identifier, source, notFoundCode)
	}

	// DAO visibility means the caller may see this object, not that it belongs to
	// the required tenant/project. Check the loaded row for both lookup paths.
	metadata := object.GetMetadata()
	if metadata == nil {
		return zero, grpcstatus.Errorf(grpccodes.Internal, "resolved %s '%s' has no metadata", kind, identifier)
	}
	if metadata.GetTenant() != scope.tenant || metadata.GetProject() != scope.project {
		return zero, referenceNotFoundError(notFoundCode, kind, identifier, source)
	}
	if name != "" && metadata.GetName() != name {
		return zero, grpcstatus.Errorf(grpccodes.InvalidArgument, "%s reference%s: id and name do not refer to the same resource", kind, source)
	}
	return object, nil
}

// selectedReferenceScope builds the lookup scope for a full reference.
// An explicit tenant takes precedence; shared=true is the legacy fallback.
// The reference's project is always used directly: an empty project selects the
// tenant's default/root project rather than inheriting the owner's project.
// Code that needs owner-project inheritance (for example, template defaults)
// must call inheritReferenceScope before resolution so the reference carries
// the intended project explicitly.
func selectedReferenceScope(scope referenceScope, tenant string, shared bool, project string) (referenceScope, error) {
	if tenant != "" && shared && tenant != auth.SharedTenant {
		return referenceScope{}, grpcstatus.Error(
			grpccodes.InvalidArgument,
			"reference has conflicting tenant and shared selectors",
		)
	}

	result := scope
	if tenant != "" {
		result.tenant = tenant
	} else if shared {
		result.tenant = auth.SharedTenant
	}
	result.project = project
	return result, nil
}

// inheritReferenceScope fills the tenant and, for name-based references, the project
// when a default is copied from owner. Legacy ID references keep their selectors so
// they can still resolve in the shared tenant. Explicit selectors are preserved.
func inheritReferenceScope(ref fullResourceReference, owner *privatev1.Metadata) {
	if ref.GetTenant() != "" {
		return
	}
	legacy, hasShared := ref.(legacyResourceReference)
	if hasShared && (ref.GetId() != "" || legacy.GetShared()) {
		return
	}
	ref.SetTenant(owner.GetTenant())
	if hasShared {
		legacy.SetShared(owner.GetTenant() == auth.SharedTenant)
	}
	if ref.GetId() == "" && ref.GetProject() == "" {
		ref.SetProject(owner.GetProject())
	}
}

// validateDependencyOwnerScope checks that the target belongs to the explicit tenant when
// one is selected. Without one, the compatibility behavior allows targets in the owner's or
// shared tenant. Project checks for local references belong to resolveResourceInScope.
// kind names the referenced type in errors; source adds the referencing field, or is empty.
func validateDependencyOwnerScope(owner referenceScope, target *privatev1.Metadata, tenant, kind, source string) error {
	if tenant != "" {
		if target.GetTenant() != tenant {
			return grpcstatus.Errorf(
				grpccodes.InvalidArgument,
				"%s reference%s must belong to the selected tenant",
				kind, source,
			)
		}
		return nil
	}
	if target.GetTenant() != auth.SharedTenant && target.GetTenant() != owner.tenant {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%s reference%s must belong to the owning tenant or shared tenant", kind, source)
	}
	return nil
}

// validatePlatformReference rejects a reference to a platform-scoped resource that does not
// target the shared tenant. Platform-scoped resources (for example bare metal instance types)
// always live in the shared tenant, so callers must select shared and must not set a project.
// kind names the referenced type in errors; source adds the referencing field, or is empty.
func validatePlatformReference(reference fullResourceReference, kind, source string) error {
	scope, err := selectedReferenceScope(
		referenceScope{}, reference.GetTenant(), usesLegacySharedSelector(reference), reference.GetProject(),
	)
	if err != nil {
		return err
	}
	if scope.tenant != auth.SharedTenant {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%s reference%s must select the shared tenant", kind, source)
	}
	if reference.GetProject() != "" {
		return grpcstatus.Errorf(grpccodes.InvalidArgument, "%s reference%s must not set project", kind, source)
	}
	return nil
}

// getReferenceResource reads a stored object by ID using caller visibility and the
// request transaction. It does not check ownership, deletion, or readiness.
func getReferenceResource[O dao.Object](ctx context.Context, resourceDao *dao.GenericDAO[O], id string) (O, error) {
	return executeReferenceGet(ctx, resourceDao.Get().SetId(id))
}

// getLockedReferenceResource takes an exclusive row lock until the request transaction ends.
func getLockedReferenceResource[O dao.Object](ctx context.Context, resourceDao *dao.GenericDAO[O], id string) (O, error) {
	return executeReferenceGet(ctx, resourceDao.Get().SetId(id).SetLock(true))
}

func getShareLockedReferenceResource[O dao.Object](ctx context.Context, resourceDao *dao.GenericDAO[O], id string) (O, error) {
	return executeReferenceGet(ctx, resourceDao.Get().SetId(id).SetShareLock(true))
}

func executeReferenceGet[O dao.Object](ctx context.Context, request *dao.GetRequest[O]) (O, error) {
	response, err := request.Do(ctx)
	if err != nil {
		var zero O
		return zero, err
	}
	return response.GetObject(), nil
}

// referenceIdentifier chooses the supplied ID, or otherwise the name, for diagnostic messages.
func referenceIdentifier(id, name string) string {
	if id != "" {
		return id
	}
	return name
}

// referenceNotFoundError reports a missing target with the caller-selected gRPC code.
// kind names the resource type, identifier is the requested ID or name, and source is an
// optional suffix identifying the referencing field, for example " in fields.disk_image".
func referenceNotFoundError(code grpccodes.Code, kind, identifier, source string) error {
	return grpcstatus.Errorf(code, "%s '%s'%s not found", kind, identifier, source)
}

// resourceLookupError translates err from either a scoped name lookup or DAO Get into a
// gRPC error. kind names the resource type, identifier is the requested ID/name, and source
// is an optional error suffix identifying the referencing field. notFoundCode controls the
// missing-target response; denied access and deadlocks retain their own status codes.
// Unexpected failures return Internal without exposing database details.
func resourceLookupError(err error, kind, identifier, source string, notFoundCode grpccodes.Code) error {
	// The scoped name lookup and DAO Get use different not-found error types.
	var lookupNotFound interface{ IsNotFound() bool }
	if errors.As(err, &lookupNotFound) && lookupNotFound.IsNotFound() {
		return referenceNotFoundError(notFoundCode, kind, identifier, source)
	}
	var notFoundErr *dao.ErrNotFound
	if errors.As(err, &notFoundErr) {
		return referenceNotFoundError(notFoundCode, kind, identifier, source)
	}
	var deniedErr *dao.ErrDenied
	if errors.As(err, &deniedErr) {
		return grpcstatus.Errorf(grpccodes.PermissionDenied, "%s", deniedErr.Reason)
	}
	var deadlockErr *dao.ErrDeadlock
	if errors.As(err, &deadlockErr) {
		return grpcstatus.Errorf(grpccodes.Aborted, "%s", deadlockErr.Error())
	}
	return grpcstatus.Errorf(grpccodes.Internal, "failed to retrieve %s '%s'%s", kind, identifier, source)
}

// canonicalComputeInstanceTemplateReference copies the resolved object's ID, name,
// tenant, and project into a new reference.
func canonicalComputeInstanceTemplateReference(resolved *privatev1.ComputeInstanceTemplate) *privatev1.ComputeInstanceTemplateReference {
	return privatev1.ComputeInstanceTemplateReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
	}.Build()
}

// canonicalClusterTemplateReference copies the resolved object's ID, name, tenant,
// project, and compatibility shared selector into a new reference.
func canonicalClusterTemplateReference(resolved *privatev1.ClusterTemplate) *privatev1.ClusterTemplateReference {
	return privatev1.ClusterTemplateReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
		Shared:  resolved.GetMetadata().GetTenant() == auth.SharedTenant,
	}.Build()
}

// canonicalBareMetalInstanceTemplateReference copies the resolved object's ID, name,
// tenant, project, and compatibility shared selector into a new reference.
func canonicalBareMetalInstanceTemplateReference(resolved *privatev1.BareMetalInstanceTemplate) *privatev1.BareMetalInstanceTemplateReference {
	return privatev1.BareMetalInstanceTemplateReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
		Shared:  resolved.GetMetadata().GetTenant() == auth.SharedTenant,
	}.Build()
}

// canonicalInstanceTypeReference copies the resolved object's ID, name, tenant, and project
// into a new reference.
func canonicalInstanceTypeReference(resolved *privatev1.InstanceType) *privatev1.InstanceTypeReference {
	return privatev1.InstanceTypeReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
	}.Build()
}

// canonicalDiskImageReference copies the resolved object's ID, name, tenant, project,
// and compatibility shared selector into a new reference.
func canonicalDiskImageReference(resolved *privatev1.DiskImage) *privatev1.DiskImageReference {
	return privatev1.DiskImageReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
		Shared:  resolved.GetMetadata().GetTenant() == auth.SharedTenant,
	}.Build()
}

// canonicalStorageTierReference copies the resolved object's ID and name into a new reference.
func canonicalStorageTierReference(resolved *privatev1.StorageTier) *privatev1.StorageTierReference {
	return privatev1.StorageTierReference_builder{Id: resolved.GetId(), Name: resolved.GetMetadata().GetName()}.Build()
}

// canonicalSecretLocalReference copies the resolved object's ID and name into a new local reference.
func canonicalSecretLocalReference(resolved *privatev1.Secret) *privatev1.SecretLocalReference {
	return privatev1.SecretLocalReference_builder{Id: resolved.GetId(), Name: resolved.GetMetadata().GetName()}.Build()
}

// canonicalBareMetalInstanceTypeReference copies the resolved object's ID, name, tenant,
// project, and compatibility shared selector into a new reference.
func canonicalBareMetalInstanceTypeReference(resolved *privatev1.BareMetalInstanceType) *privatev1.BareMetalInstanceTypeReference {
	return privatev1.BareMetalInstanceTypeReference_builder{
		Id:      resolved.GetId(),
		Name:    resolved.GetMetadata().GetName(),
		Tenant:  resolved.GetMetadata().GetTenant(),
		Project: resolved.GetMetadata().GetProject(),
		Shared:  resolved.GetMetadata().GetTenant() == auth.SharedTenant,
	}.Build()
}

// canonicalSubnetLocalReference copies the resolved object's ID and name into a new local reference.
func canonicalSubnetLocalReference(resolved *privatev1.Subnet) *privatev1.SubnetLocalReference {
	return privatev1.SubnetLocalReference_builder{Id: resolved.GetId(), Name: resolved.GetMetadata().GetName()}.Build()
}

// canonicalSecurityGroupLocalReference copies the resolved object's ID and name into a new local reference.
func canonicalSecurityGroupLocalReference(resolved *privatev1.SecurityGroup) *privatev1.SecurityGroupLocalReference {
	return privatev1.SecurityGroupLocalReference_builder{Id: resolved.GetId(), Name: resolved.GetMetadata().GetName()}.Build()
}
