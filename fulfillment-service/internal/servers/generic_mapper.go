/*
Copyright (c) 2025 Red Hat Inc.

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
	"slices"
	"strings"

	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	metadatautil "github.com/osac-project/osac/fulfillment-service/internal/metadata"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
)

// GenericMapperBuilder contains the data and logic neede to create new generic mapper.
type GenericMapperBuilder[From, To proto.Message] struct {
	logger                     *slog.Logger
	strict                     bool
	ignoredFields              []any
	userReferenceLookup        references.ReferenceLookupFunc
	secretReferenceLookup      references.ReferenceLookupFunc
	secretReferenceBatchLookup secretReferenceBatchLookupFunc
}

// GenericMapper is knows how to map the private representation of an object to the corresponding public representation,
// and the other way around.
type GenericMapper[From, To proto.Message] struct {
	logger                     *slog.Logger
	strict                     bool
	ignoredFieldNames          map[protoreflect.Name]bool
	ignoredFieldFullNames      map[protoreflect.FullName]bool
	userReferenceLookup        references.ReferenceLookupFunc
	secretReferenceLookup      references.ReferenceLookupFunc
	secretReferenceBatchLookup secretReferenceBatchLookupFunc
}

type secretReferenceLookupCacheKey struct{}

type secretReferenceLookupCache struct {
	results map[secretReferenceLookupRequest]secretReferenceLookupResult
}

// newPublicMapper configures public projection with metadata-only Secret lookups.
func newPublicMapper[From, To proto.Message](
	logger *slog.Logger,
	tenancy auth.TenancyLogic,
) (*GenericMapper[From, To], error) {
	lookup, err := newSecretReferenceLookup(logger, tenancy)
	if err != nil {
		return nil, err
	}
	batchLookup, err := newSecretReferenceBatchLookup(tenancy)
	if err != nil {
		return nil, err
	}
	return NewGenericMapper[From, To]().
		SetLogger(logger).
		SetSecretReferenceLookup(lookup).
		SetSecretReferenceBatchLookup(batchLookup).
		Build()
}

// NewGenericMapper creates a builder that can then be used to configure and create a new generic mapper.
func NewGenericMapper[From, To proto.Message]() *GenericMapperBuilder[From, To] {
	return &GenericMapperBuilder[From, To]{}
}

// SetLogger sets the logger. This is mandatory.
func (b *GenericMapperBuilder[From, To]) SetLogger(value *slog.Logger) *GenericMapperBuilder[From, To] {
	b.logger = value
	return b
}

// SetStrict sets the flag if the copy should be strict, meaning that it will fail if there are fields in the `from`
// object that don't exist in the `to` object. This is optional and the default is `false`.
func (b *GenericMapperBuilder[From, To]) SetStrict(value bool) *GenericMapperBuilder[From, To] {
	b.strict = value
	return b
}

// SetUserReferenceLookup configures the scoped lookup used to redact UserReferences before they
// are returned from a public mapper. A lookup that cannot find a reference in its allowed scopes
// is redacted as well.
func (b *GenericMapperBuilder[From, To]) SetUserReferenceLookup(
	value references.ReferenceLookupFunc,
) *GenericMapperBuilder[From, To] {
	b.userReferenceLookup = value
	return b
}

// SetSecretReferenceLookup configures metadata lookup for Secret references before public projection.
func (b *GenericMapperBuilder[From, To]) SetSecretReferenceLookup(
	value references.ReferenceLookupFunc,
) *GenericMapperBuilder[From, To] {
	b.secretReferenceLookup = value
	return b
}

// SetSecretReferenceBatchLookup configures metadata lookup for a batch of Secret references before public projection.
func (b *GenericMapperBuilder[From, To]) SetSecretReferenceBatchLookup(
	value secretReferenceBatchLookupFunc,
) *GenericMapperBuilder[From, To] {
	b.secretReferenceBatchLookup = value
	return b
}

// AddIgnoredFields adds a set of fields to be omitted when mapping. The values passed can be of the following types:
//
// string - This should be a field name, for example 'status' and then any field with that name in any object will
// be ignored.
//
// protoreflect.Name - Like string.
//
// protoreflect.FullName - This indicates a field of a particular type. For example, if the value is
// 'osac.public.v1.Cluster.status' then only the 'status' field of the 'osac.public.v1.Cluster' object will be ignored.
func (b *GenericMapperBuilder[Fro, To]) AddIgnoredFields(values ...any) *GenericMapperBuilder[Fro, To] {
	b.ignoredFields = append(b.ignoredFields, values...)
	return b
}

// Build uses the configuration stored in the builder to create and configure a new generic mapper.
func (b *GenericMapperBuilder[From, To]) Build() (result *GenericMapper[From, To], err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	// Create the sets of ignored fields:
	ignoredFieldNames := make(map[protoreflect.Name]bool)
	ignoredFieldFullNames := make(map[protoreflect.FullName]bool)
	for i, ignoredField := range b.ignoredFields {
		switch ignoredField := ignoredField.(type) {
		case string:
			if strings.Contains(ignoredField, ".") {
				ignoredFieldFullNames[protoreflect.FullName(ignoredField)] = true
			} else {
				ignoredFieldNames[protoreflect.Name(ignoredField)] = true
			}
		case protoreflect.Name:
			ignoredFieldNames[ignoredField] = true
		case protoreflect.FullName:
			ignoredFieldFullNames[ignoredField] = true
		default:
			err = fmt.Errorf(
				"ignored fields should be strings or protocol buffers field names, but value %d is "+
					"of type '%T'",
				i, ignoredField,
			)
			return
		}
	}

	// Create and populate the object:
	result = &GenericMapper[From, To]{
		logger:                     b.logger,
		ignoredFieldNames:          ignoredFieldNames,
		ignoredFieldFullNames:      ignoredFieldFullNames,
		userReferenceLookup:        b.userReferenceLookup,
		secretReferenceLookup:      b.secretReferenceLookup,
		secretReferenceBatchLookup: b.secretReferenceBatchLookup,
		strict:                     b.strict,
	}
	return
}

// Copy copies the data from the `from` object into the `to` object.
func (m *GenericMapper[From, To]) Copy(ctx context.Context, from From, to To) error {
	fromReflect := from.ProtoReflect()
	toReflect := to.ProtoReflect()
	if !fromReflect.IsValid() || !toReflect.IsValid() {
		return nil
	}
	if err := validatePublicObjectMetadata(from); err != nil {
		return err
	}
	if err := m.copyMessage(fromReflect, toReflect); err != nil {
		return err
	}
	if toReflect.Descriptor().ParentFile().Package() == "osac.public.v1" {
		var err error
		ctx, err = m.prepareSecretReferenceLookups(ctx, from)
		if err != nil {
			return err
		}
		filterReservedMetadata(toReflect)
		secretReferenceLookup := m.secretReferenceLookup
		if cache, ok := ctx.Value(secretReferenceLookupCacheKey{}).(*secretReferenceLookupCache); ok {
			secretReferenceLookup = cache.wrap(secretReferenceLookup)
		}
		if err := filterSystemTenantReferences(
			ctx, toReflect, ownerTenant(fromReflect),
			m.userReferenceLookup, secretReferenceLookup,
		); err != nil {
			return err
		}
	}
	return nil
}

func (m *GenericMapper[From, To]) prepareSecretReferenceLookups(
	ctx context.Context,
	messages ...From,
) (context.Context, error) {
	if m.secretReferenceBatchLookup == nil || len(messages) == 0 {
		return ctx, nil
	}
	if _, ok := ctx.Value(secretReferenceLookupCacheKey{}).(*secretReferenceLookupCache); ok {
		return ctx, nil
	}

	uniqueRequests := make(map[secretReferenceLookupRequest]struct{})
	for _, message := range messages {
		collectSecretReferenceLookupRequests(message.ProtoReflect(), "", uniqueRequests)
	}
	if len(uniqueRequests) == 0 {
		return ctx, nil
	}

	requests := make([]secretReferenceLookupRequest, 0, len(uniqueRequests))
	for request := range uniqueRequests {
		requests = append(requests, request)
	}
	results, err := m.secretReferenceBatchLookup(ctx, requests)
	if err != nil {
		return ctx, secretReferenceProjectionError{cause: err}
	}
	return context.WithValue(ctx, secretReferenceLookupCacheKey{}, &secretReferenceLookupCache{results: results}), nil
}

func collectSecretReferenceLookupRequests(
	message protoreflect.Message,
	scopeTenant string,
	requests map[secretReferenceLookupRequest]struct{},
) {
	if !message.IsValid() {
		return
	}
	if metadataField := message.Descriptor().Fields().ByName("metadata"); metadataField != nil && message.Has(metadataField) {
		scopeTenant = ownerTenant(message)
	}
	if message.Descriptor().Name() == "SecretReference" {
		fields := message.Descriptor().Fields()
		id := message.Get(fields.ByName("id")).String()
		if id != "" {
			tenant := message.Get(fields.ByName("tenant")).String()
			sharedField := fields.ByName("shared")
			shared := sharedField != nil && message.Get(sharedField).Bool()
			if tenant == "" {
				if shared {
					tenant = auth.SharedTenant
				} else {
					tenant = scopeTenant
				}
			}
			project := message.Get(fields.ByName("project")).String()
			if isProtectedSecretScope(tenant, project) {
				return
			}
			name := message.Get(fields.ByName("name")).String()
			requests[secretReferenceLookupRequest{
				tenant: tenant, project: project, id: id, name: name,
			}] = struct{}{}
		}
		return
	}

	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if field.IsList() {
			if field.Message() == nil {
				continue
			}
			list := message.Get(field).List()
			for j := range list.Len() {
				collectSecretReferenceLookupRequests(list.Get(j).Message(), scopeTenant, requests)
			}
			continue
		}
		if field.IsMap() {
			if field.MapValue().Message() == nil {
				continue
			}
			values := message.Get(field).Map()
			values.Range(func(key protoreflect.MapKey, value protoreflect.Value) bool {
				collectSecretReferenceLookupRequests(value.Message(), scopeTenant, requests)
				return true
			})
			continue
		}
		if field.Message() != nil && message.Has(field) {
			collectSecretReferenceLookupRequests(message.Get(field).Message(), scopeTenant, requests)
		}
	}
}

func (c *secretReferenceLookupCache) wrap(lookup references.ReferenceLookupFunc) references.ReferenceLookupFunc {
	return func(ctx context.Context, tenant, project, id, name string) (*references.ResolvedRef, error) {
		result, ok := c.results[secretReferenceLookupRequest{
			tenant: tenant, project: project, id: id, name: name,
		}]
		if !ok {
			if lookup == nil {
				return nil, errors.New("secret reference metadata lookup is not configured")
			}
			return lookup(ctx, tenant, project, id, name)
		}
		return result.resolved, result.err
	}
}

const reservedMetadataError = "Label or annotation is reserved for use by the system."

const metadataDescriptionReadOnlyError = "field 'metadata.description' is read-only"

func validatePublicMetadataDescription(message protoreflect.Message) error {
	field := message.Descriptor().Fields().ByName("description")
	if field != nil && message.Has(field) {
		return grpcstatus.Error(grpccodes.InvalidArgument, metadataDescriptionReadOnlyError)
	}
	return nil
}

func restoreReservedMetadata(current, candidate proto.Message) {
	if current == nil || candidate == nil {
		return
	}
	currentMessage := current.ProtoReflect()
	candidateMessage := candidate.ProtoReflect()
	if !currentMessage.IsValid() || !candidateMessage.IsValid() ||
		currentMessage.Descriptor().FullName() != candidateMessage.Descriptor().FullName() {
		return
	}
	currentMetadataField := currentMessage.Descriptor().Fields().ByName("metadata")
	candidateMetadataField := candidateMessage.Descriptor().Fields().ByName("metadata")
	if currentMetadataField == nil || candidateMetadataField == nil ||
		currentMetadataField.Message() == nil || candidateMetadataField.Message() == nil ||
		!currentMessage.Has(currentMetadataField) {
		return
	}
	currentMetadata := currentMessage.Get(currentMetadataField).Message()
	hasCurrentReservedMetadata := false
	for _, name := range []protoreflect.Name{"labels", "annotations"} {
		currentField := currentMetadata.Descriptor().Fields().ByName(name)
		if currentField == nil || !currentField.IsMap() || currentField.MapValue().Kind() != protoreflect.StringKind {
			continue
		}
		currentMetadata.Get(currentField).Map().Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
			if metadatautil.IsReservedMetadataKey(key.String()) {
				hasCurrentReservedMetadata = true
				return false
			}
			return true
		})
	}
	if !candidateMessage.Has(candidateMetadataField) && !hasCurrentReservedMetadata {
		return
	}
	candidateMetadata := candidateMessage.Mutable(candidateMetadataField).Message()
	for _, name := range []protoreflect.Name{"labels", "annotations"} {
		currentField := currentMetadata.Descriptor().Fields().ByName(name)
		candidateField := candidateMetadata.Descriptor().Fields().ByName(name)
		if currentField == nil || candidateField == nil || !currentField.IsMap() || !candidateField.IsMap() ||
			currentField.MapValue().Kind() != protoreflect.StringKind || candidateField.MapValue().Kind() != protoreflect.StringKind {
			continue
		}
		candidateValues := candidateMetadata.Mutable(candidateField).Map()
		var candidateReservedKeys []protoreflect.MapKey
		candidateValues.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
			if metadatautil.IsReservedMetadataKey(key.String()) {
				candidateReservedKeys = append(candidateReservedKeys, key)
			}
			return true
		})
		for _, key := range candidateReservedKeys {
			candidateValues.Clear(key)
		}
		currentMetadata.Get(currentField).Map().Range(func(key protoreflect.MapKey, value protoreflect.Value) bool {
			if metadatautil.IsReservedMetadataKey(key.String()) {
				candidateValues.Set(key, value)
			}
			return true
		})
	}
}

func walkPublicMetadata(message protoreflect.Message, visit func(protoreflect.Message) error) error {
	if !message.IsValid() {
		return nil
	}
	if message.Descriptor().FullName() == "osac.public.v1.Metadata" {
		if err := visit(message); err != nil {
			return err
		}
	}

	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if !message.Has(field) {
			continue
		}
		if field.IsList() {
			if field.Message() == nil {
				continue
			}
			list := message.Get(field).List()
			for j := range list.Len() {
				if err := walkPublicMetadata(list.Get(j).Message(), visit); err != nil {
					return err
				}
			}
			continue
		}
		if field.IsMap() {
			if field.MapValue().Message() == nil {
				continue
			}
			var validationErr error
			message.Get(field).Map().Range(func(_ protoreflect.MapKey, value protoreflect.Value) bool {
				validationErr = walkPublicMetadata(value.Message(), visit)
				return validationErr == nil
			})
			if validationErr != nil {
				return validationErr
			}
			continue
		}
		if field.Message() != nil {
			if err := walkPublicMetadata(message.Get(field).Message(), visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func validatePublicMetadata(message protoreflect.Message) error {
	return walkPublicMetadata(message, func(metadata protoreflect.Message) error {
		if err := validatePublicMetadataDescription(metadata); err != nil {
			return err
		}
		for _, name := range []protoreflect.Name{"labels", "annotations"} {
			field := metadata.Descriptor().Fields().ByName(name)
			if field == nil || !metadata.Has(field) {
				continue
			}
			reserved := false
			metadata.Get(field).Map().Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
				reserved = metadatautil.IsReservedMetadataKey(key.String())
				return !reserved
			})
			if reserved {
				return grpcstatus.Error(grpccodes.InvalidArgument, reservedMetadataError)
			}
		}
		return nil
	})
}

func validatePublicObjectMetadata(object proto.Message) error {
	if object == nil {
		return nil
	}
	message := object.ProtoReflect()
	if !message.IsValid() || message.Descriptor().ParentFile().Package() != "osac.public.v1" {
		return nil
	}
	return validatePublicMetadata(message)
}

func publicInputMappingError(err error, message string) error {
	if grpcstatus.Code(err) == grpccodes.InvalidArgument {
		return err
	}
	return grpcstatus.Error(grpccodes.Internal, message)
}

func filterReservedMetadata(message protoreflect.Message) {
	_ = walkPublicMetadata(message, func(metadata protoreflect.Message) error {
		for _, name := range []protoreflect.Name{"labels", "annotations"} {
			field := metadata.Descriptor().Fields().ByName(name)
			if field == nil || !metadata.Has(field) {
				continue
			}
			values := metadata.Get(field).Map()
			var reservedKeys []protoreflect.MapKey
			values.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
				if metadatautil.IsReservedMetadataKey(key.String()) {
					reservedKeys = append(reservedKeys, key)
				}
				return true
			})
			for _, key := range reservedKeys {
				values.Clear(key)
			}
		}
		return nil
	})
}

// filterSystemTenantReferences removes identifiers for system-tenant resources from public
// references while retaining the reference messages in their original positions. User references
// are resolved in their selected or owner/shared scope before their identifiers are retained.
func filterSystemTenantReferences(
	ctx context.Context,
	message protoreflect.Message,
	scopeTenant string,
	userReferenceLookup references.ReferenceLookupFunc,
	secretReferenceLookup references.ReferenceLookupFunc,
) error {
	if !message.IsValid() {
		return nil
	}
	if metadataField := message.Descriptor().Fields().ByName("metadata"); metadataField != nil && message.Has(metadataField) {
		scopeTenant = ownerTenant(message)
	}
	if isFullResourceReference(message.Descriptor()) {
		tenantField := message.Descriptor().Fields().ByName("tenant")
		if message.Get(tenantField).String() == auth.SystemTenant {
			clearFullResourceReference(message)
			return nil
		}
		if message.Descriptor().Name() == "SecretReference" {
			protected, err := secretReferenceIsProtected(
				ctx, message, scopeTenant, secretReferenceLookup,
			)
			if errors.Is(err, errSecretReferenceOutsideVisibility) {
				// This result identifies an ordinary target. Visibility of the owning
				// resource already controls access to its reference fields.
				return nil
			}
			if errors.Is(err, errSecretReferenceMetadataNotFound) {
				// A deleted target has no metadata to expose. Hide its identifiers
				// while allowing the owning resource to be read or deleted.
				clearFullResourceReference(message)
				return nil
			}
			if err != nil {
				clearFullResourceReference(message)
				return err
			}
			if protected {
				clearFullResourceReference(message)
				return nil
			}
		}

		if message.Descriptor().Name() == "UserReference" &&
			message.Get(tenantField).String() == "" && userReferenceLookup != nil {
			if err := retainVisibleUserReference(ctx, message, scopeTenant, userReferenceLookup); err != nil {
				return err
			}
		}
	}

	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if !message.Has(field) {
			continue
		}
		if field.IsList() {
			if field.Message() == nil {
				continue
			}
			list := message.Mutable(field).List()
			for j := range list.Len() {
				if err := filterSystemTenantReferences(
					ctx, list.Get(j).Message(), scopeTenant,
					userReferenceLookup, secretReferenceLookup,
				); err != nil {
					return err
				}
			}
			continue
		}
		if field.IsMap() {
			if field.MapValue().Message() == nil {
				continue
			}
			values := message.Mutable(field).Map()
			var keys []protoreflect.MapKey
			values.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
				keys = append(keys, key)
				return true
			})
			for _, key := range keys {
				if err := filterSystemTenantReferences(
					ctx, values.Mutable(key).Message(), scopeTenant,
					userReferenceLookup, secretReferenceLookup,
				); err != nil {
					return err
				}
			}
			continue
		}
		if field.Message() != nil {
			if err := filterSystemTenantReferences(
				ctx, message.Mutable(field).Message(), scopeTenant,
				userReferenceLookup, secretReferenceLookup,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

func secretReferenceIsProtected(
	ctx context.Context,
	reference protoreflect.Message,
	ownerTenant string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	fields := reference.Descriptor().Fields()
	tenant := reference.Get(fields.ByName("tenant")).String()
	sharedField := fields.ByName("shared")
	shared := sharedField != nil && reference.Get(sharedField).Bool()
	if tenant == "" {
		switch {
		case shared:
			tenant = auth.SharedTenant
		default:
			tenant = ownerTenant
		}
	}

	project := reference.Get(fields.ByName("project")).String()
	if isProtectedSecretScope(tenant, project) {
		return true, nil
	}

	id := reference.Get(fields.ByName("id")).String()
	name := reference.Get(fields.ByName("name")).String()
	if id == "" && name == "" {
		return false, nil
	}
	// Full references use their project directly. An ID lookup is still needed
	// even when both scope fields are set because ID-based lookups are tenant-
	// scoped and the resolved metadata determines whether the target is protected.
	if id == "" && tenant != "" && project != "" {
		return false, nil
	}
	if lookup == nil {
		return false, errors.New("failed to resolve Secret reference metadata for public projection")
	}

	resolved, err := lookup(ctx, tenant, project, id, name)
	if err != nil {
		return false, secretReferenceProjectionError{cause: err}
	}
	if resolved == nil {
		return false, errors.New("failed to resolve Secret reference metadata for public projection")
	}
	resolvedTenant := resolved.Tenant
	if resolvedTenant == "" {
		resolvedTenant = tenant
	}
	resolvedProject := resolved.Project
	if resolvedProject == "" {
		resolvedProject = project
	}
	if resolvedTenant == "" {
		return false, errors.New("failed to resolve Secret reference metadata for public projection")
	}
	return isProtectedSecretScope(resolvedTenant, resolvedProject), nil
}

type secretReferenceProjectionError struct {
	cause error
}

func (e secretReferenceProjectionError) Error() string {
	return "failed to resolve Secret reference metadata for public projection"
}

func (e secretReferenceProjectionError) Unwrap() error {
	return e.cause
}

func retainVisibleUserReference(
	ctx context.Context,
	message protoreflect.Message,
	ownerTenant string,
	lookup references.ReferenceLookupFunc,
) error {
	idField := message.Descriptor().Fields().ByName("id")
	nameField := message.Descriptor().Fields().ByName("name")
	if message.Get(idField).String() == "" {
		return nil
	}

	tenantField := message.Descriptor().Fields().ByName("tenant")
	tenant := message.Get(tenantField).String()
	project := message.Get(message.Descriptor().Fields().ByName("project")).String()
	sharedField := message.Descriptor().Fields().ByName("shared")
	shared := sharedField != nil && message.Get(sharedField).Bool()

	scopes := []string{}
	switch {
	case tenant != "":
		scopes = append(scopes, tenant)
	case shared:
		scopes = append(scopes, auth.SharedTenant)
	default:
		if ownerTenant != "" {
			scopes = append(scopes, ownerTenant)
		}
		if ownerTenant != auth.SharedTenant {
			scopes = append(scopes, auth.SharedTenant)
		}
	}

	for _, scopeTenant := range scopes {
		resolved, err := lookup(
			ctx, scopeTenant, project, message.Get(idField).String(), message.Get(nameField).String(),
		)
		if err != nil {
			var notFound interface{ IsNotFound() bool }
			if errors.As(err, &notFound) && notFound.IsNotFound() {
				continue
			}
			return fmt.Errorf("failed to resolve public user reference for redaction: %w", err)
		}
		if resolved == nil {
			continue
		}
		if resolved.Tenant != scopeTenant || resolved.Tenant == auth.SystemTenant {
			clearFullResourceReference(message)
		}
		return nil
	}

	clearFullResourceReference(message)
	return nil
}

func ownerTenant(message protoreflect.Message) string {
	metadataField := message.Descriptor().Fields().ByName("metadata")
	if metadataField == nil || !message.Has(metadataField) {
		return ""
	}
	metadata := message.Get(metadataField).Message()
	tenantField := metadata.Descriptor().Fields().ByName("tenant")
	if tenantField == nil {
		return ""
	}
	return metadata.Get(tenantField).String()
}

func clearFullResourceReference(message protoreflect.Message) {
	for _, name := range []protoreflect.Name{"id", "name", "project", "tenant", "shared"} {
		if field := message.Descriptor().Fields().ByName(name); field != nil {
			message.Clear(field)
		}
	}
}

func isFullResourceReference(descriptor protoreflect.MessageDescriptor) bool {
	name := string(descriptor.Name())
	if !strings.HasSuffix(name, "Reference") || strings.HasSuffix(name, "LocalReference") {
		return false
	}
	for _, name := range []protoreflect.Name{"id", "name", "project", "tenant"} {
		field := descriptor.Fields().ByName(name)
		if field == nil || field.Kind() != protoreflect.StringKind {
			return false
		}
	}
	return true
}

func (m *GenericMapper[From, To]) copyMessage(from, to protoreflect.Message) error {
	fromFields := from.Descriptor().Fields()
	toFields := to.Descriptor().Fields()
	for i := range fromFields.Len() {
		fromField := fromFields.Get(i)
		if m.shouldIgnore(fromField) {
			continue
		}
		toField := toFields.ByName(fromField.Name())
		if toField == nil {
			if m.strict {
				return fmt.Errorf(
					"type '%s' doesn't have a '%s' field",
					to.Descriptor().FullName(),
					fromField.Name(),
				)
			}
			continue
		}
		if m.shouldIgnore(toField) {
			continue
		}
		if !from.Has(fromField) {
			to.Clear(toField)
			continue
		}
		fromValue := from.Get(fromField)
		switch {
		case fromField.IsList():
			fromList := fromValue.List()
			toList := to.Mutable(toField).List()
			err := m.copyList(fromList, toList, fromField)
			if err != nil {
				return err
			}
		case fromField.IsMap():
			fromMap := fromValue.Map()
			toMap := to.Mutable(toField).Map()
			err := m.copyMap(fromMap, toMap, fromField.MapValue())
			if err != nil {
				return err
			}
		case fromField.Message() != nil:
			fromMessage := fromValue.Message()
			toMessage := to.Mutable(toField).Message()
			err := m.copyMessage(fromMessage, toMessage)
			if err != nil {
				return err
			}
		case fromField.Kind() == protoreflect.BytesKind:
			to.Set(toField, m.cloneBytes(fromValue))
		default:
			to.Set(toField, fromValue)
		}
	}
	return nil
}

func (m *GenericMapper[From, To]) copyList(from, to protoreflect.List, field protoreflect.FieldDescriptor) error {
	to.Truncate(0)
	for i := range from.Len() {
		fromValue := from.Get(i)
		switch {
		case field.Message() != nil:
			toValue := to.NewElement()
			err := m.copyMessage(fromValue.Message(), toValue.Message())
			if err != nil {
				return err
			}
			to.Append(toValue)
		case field.Kind() == protoreflect.BytesKind:
			to.Append(m.cloneBytes(fromValue))
		default:
			to.Append(fromValue)
		}
	}
	return nil
}

func (m *GenericMapper[From, To]) copyMap(from, to protoreflect.Map, field protoreflect.FieldDescriptor) (err error) {
	from.Range(func(fromKey protoreflect.MapKey, fromValue protoreflect.Value) bool {
		switch {
		case field.Message() != nil:
			toValue := to.NewValue()
			err = m.copyMessage(fromValue.Message(), toValue.Message())
			if err != nil {
				return false
			}
			to.Set(fromKey, toValue)
		case field.Kind() == protoreflect.BytesKind:
			to.Set(fromKey, m.cloneBytes(fromValue))
		default:
			to.Set(fromKey, fromValue)
		}
		return true
	})
	return
}

// Merge merges the data from the `from` object into the `to` object.
func (m *GenericMapper[From, To]) Merge(ctx context.Context, from From, to To) error {
	fromReflect := from.ProtoReflect()
	toReflect := to.ProtoReflect()
	if !fromReflect.IsValid() || !toReflect.IsValid() {
		return nil
	}
	return m.mergeMessage(fromReflect, toReflect)
}

func (m *GenericMapper[From, To]) mergeMessage(from, to protoreflect.Message) error {
	fromFields := from.Descriptor().Fields()
	toFields := to.Descriptor().Fields()
	for i := range fromFields.Len() {
		fromField := fromFields.Get(i)
		if m.shouldIgnore(fromField) {
			continue
		}
		toField := toFields.ByName(fromField.Name())
		if toField == nil {
			if m.strict {
				return fmt.Errorf(
					"type '%s' doesn't have a '%s' field",
					to.Descriptor().FullName(),
					fromField.Name(),
				)
			} else {
				continue
			}
		}
		if m.shouldIgnore(toField) {
			continue
		}
		if !from.Has(fromField) {
			continue
		}
		fromValue := from.Get(fromField)
		switch {
		case fromField.IsList():
			fromList := fromValue.List()
			toList := to.Mutable(toField).List()
			err := m.mergeList(fromList, toList, fromField)
			if err != nil {
				return err
			}
		case fromField.IsMap():
			fromMap := fromValue.Map()
			toMap := to.Mutable(toField).Map()
			err := m.mergeMap(fromMap, toMap, fromField.MapValue())
			if err != nil {
				return err
			}
		case fromField.Message() != nil:
			fromMessage := fromValue.Message()
			toMessage := to.Mutable(toField).Message()
			err := m.mergeMessage(fromMessage, toMessage)
			if err != nil {
				return err
			}
		case fromField.Kind() == protoreflect.BytesKind:
			to.Set(toField, m.cloneBytes(fromValue))
		default:
			to.Set(toField, fromValue)
		}
	}
	return nil
}

func (m *GenericMapper[From, To]) mergeList(from, to protoreflect.List, field protoreflect.FieldDescriptor) error {
	for i := range from.Len() {
		fromValue := from.Get(i)
		switch {
		case field.Message() != nil:
			toValue := to.NewElement()
			err := m.copyMessage(fromValue.Message(), toValue.Message())
			if err != nil {
				return err
			}
			to.Append(toValue)
		case field.Kind() == protoreflect.BytesKind:
			to.Append(m.cloneBytes(fromValue))
		default:
			to.Append(fromValue)
		}
	}
	return nil
}

func (m *GenericMapper[From, To]) mergeMap(from, to protoreflect.Map, field protoreflect.FieldDescriptor) (err error) {
	from.Range(func(fromKey protoreflect.MapKey, fromValue protoreflect.Value) bool {
		switch {
		case field.Message() != nil:
			if to.Has(fromKey) {
				toValue := to.Get(fromKey)
				err = m.mergeMessage(fromValue.Message(), toValue.Message())
				if err != nil {
					return false
				}
			} else {
				toValue := to.NewValue()
				err = m.copyMessage(fromValue.Message(), toValue.Message())
				if err != nil {
					return false
				}
				to.Set(fromKey, toValue)
			}
		case field.Kind() == protoreflect.BytesKind:
			to.Set(fromKey, m.cloneBytes(fromValue))
		default:
			to.Set(fromKey, fromValue)
		}
		return true
	})
	return
}

func (m *GenericMapper[From, To]) shouldIgnore(field protoreflect.FieldDescriptor) bool {
	return m.ignoredFieldNames[field.Name()] || m.ignoredFieldFullNames[field.FullName()]
}

func (m *GenericMapper[From, To]) cloneBytes(v protoreflect.Value) protoreflect.Value {
	return protoreflect.ValueOfBytes(slices.Clone(v.Bytes()))
}
