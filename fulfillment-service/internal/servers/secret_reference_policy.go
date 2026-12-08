/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package servers

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	celtypes "github.com/google/cel-go/common/types"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/references"
)

const publicSecretReferenceNotFoundMessage = "Secret was not found or is not visible in the selected project."

func (s *GenericServer[O]) redactProtectedSecretReferenceIDFilters(ctx context.Context, filter string) (string, error) {
	if filter == "" || s.filterDesc == nil {
		return filter, nil
	}

	parsed, issues := celSyntaxEnv.Parse(filter)
	if issues != nil && issues.Err() != nil {
		return filter, nil
	}
	ids := exactSecretReferenceIDFiltersInAST(parsed.NativeRep().Expr(), s.filterDesc)
	hasEmptyIDEquality := hasEmptySecretReferenceIDEqualities(parsed.NativeRep().Expr(), s.filterDesc)
	if len(ids) == 0 && !hasEmptyIDEquality {
		return filter, nil
	}

	requests := make([]secretReferenceLookupRequest, 0, len(ids))
	for _, id := range ids {
		requests = append(requests, secretReferenceLookupRequest{id: id})
	}
	results := make(map[secretReferenceLookupRequest]secretReferenceLookupResult, len(requests))
	if len(requests) > 0 {
		var err error
		results, err = s.secretBatchLookup(ctx, requests)
		if err != nil {
			return "", err
		}
	}
	protectedIDs := make(map[string]struct{})
	for _, request := range requests {
		result, ok := results[request]
		if !ok {
			return "", errors.New("failed to resolve Secret reference metadata for public filter")
		}
		if errors.Is(result.err, errSecretReferenceMetadataNotFound) ||
			errors.Is(result.err, errSecretReferenceMetadataAmbiguous) ||
			errors.Is(result.err, errSecretReferenceOutsideVisibility) {
			protectedIDs[request.id] = struct{}{}
			continue
		}
		if result.err != nil {
			return "", result.err
		}
		if result.resolved == nil {
			return "", errors.New("failed to resolve Secret reference metadata for public filter")
		}
		if result.resolved.Tenant == auth.SystemTenant ||
			auth.IsInReservedSystemProjectScope(result.resolved.Tenant, result.resolved.Project) {
			protectedIDs[request.id] = struct{}{}
		}
	}
	if len(protectedIDs) == 0 && !hasEmptyIDEquality {
		return filter, nil
	}

	// Public projections redact protected reference IDs to empty strings. Rewrite each
	// equality against one of those IDs to false before the DAO evaluates the filter,
	// preserving other OR branches without allowing a hidden ID to affect results or totals.
	rewritten := ast.Copy(parsed.NativeRep())
	redactProtectedSecretReferenceIDEqualities(rewritten.Expr(), s.filterDesc, protectedIDs)
	// Unparsing prefers the original source form of CEL macros. Redact those source
	// expressions too, or the expanded-tree change would be lost during serialization.
	for id, macroCall := range rewritten.SourceInfo().MacroCalls() {
		redactProtectedSecretReferenceIDEqualities(macroCall, s.filterDesc, protectedIDs)
		rewritten.SourceInfo().SetMacroCall(id, macroCall)
	}
	redactedFilter, err := cel.ExprToString(rewritten.Expr(), rewritten.SourceInfo())
	if err != nil {
		return "", fmt.Errorf("failed to redact protected Secret ID filter: %w", err)
	}
	return redactedFilter, nil
}

func redactProtectedSecretReferenceIDEqualities(
	root ast.Expr,
	descriptor protoreflect.MessageDescriptor,
	protectedIDs map[string]struct{},
) {
	factory := ast.NewExprFactory()
	ast.PreOrderVisit(root, ast.NewExprVisitor(func(expression ast.Expr) {
		if expression.Kind() != ast.CallKind {
			return
		}
		call := expression.AsCall()
		if call.FunctionName() != operators.Equals || len(call.Args()) != 2 {
			return
		}
		args := call.Args()
		for _, pair := range [][2]ast.Expr{{args[0], args[1]}, {args[1], args[0]}} {
			id, ok := secretReferenceIDStringLiteral(pair[0], pair[1], descriptor)
			_, protected := protectedIDs[id]
			if ok && (id == "" || protected) {
				expression.SetKindCase(factory.NewLiteral(expression.ID(), celtypes.False))
				return
			}
		}
	}))
}

func hasEmptySecretReferenceIDEqualities(root ast.Expr, descriptor protoreflect.MessageDescriptor) bool {
	found := false
	ast.PreOrderVisit(root, ast.NewExprVisitor(func(current ast.Expr) {
		if found || current.Kind() != ast.CallKind {
			return
		}
		call := current.AsCall()
		if call.FunctionName() != operators.Equals || len(call.Args()) != 2 {
			return
		}
		args := call.Args()
		for _, pair := range [][2]ast.Expr{{args[0], args[1]}, {args[1], args[0]}} {
			if id, ok := secretReferenceIDStringLiteral(pair[0], pair[1], descriptor); ok && id == "" {
				found = true
				return
			}
		}
	}))
	return found
}

func exactSecretReferenceIDFilters(filter string, descriptor protoreflect.MessageDescriptor) ([]string, bool) {
	if filter == "" || descriptor == nil {
		return nil, false
	}

	parsed, issues := celSyntaxEnv.Parse(filter)
	if issues != nil && issues.Err() != nil {
		return nil, false
	}

	ids := exactSecretReferenceIDFiltersInAST(parsed.NativeRep().Expr(), descriptor)
	return ids, len(ids) > 0
}

func exactSecretReferenceIDFiltersInAST(root ast.Expr, descriptor protoreflect.MessageDescriptor) []string {
	seenIDs := make(map[string]struct{})
	var ids []string
	ast.PreOrderVisit(root, ast.NewExprVisitor(func(current ast.Expr) {
		if current.Kind() != ast.CallKind {
			return
		}
		call := current.AsCall()
		if call.FunctionName() != operators.Equals || len(call.Args()) != 2 {
			return
		}
		args := call.Args()
		for _, pair := range [][2]ast.Expr{{args[0], args[1]}, {args[1], args[0]}} {
			if id, ok := secretReferenceIDLiteral(pair[0], pair[1], descriptor); ok {
				if _, seen := seenIDs[id]; !seen {
					seenIDs[id] = struct{}{}
					ids = append(ids, id)
				}
				break
			}
		}
	}))
	return ids
}

func secretReferenceIDLiteral(
	fieldExpr ast.Expr,
	valueExpr ast.Expr,
	descriptor protoreflect.MessageDescriptor,
) (string, bool) {
	id, ok := secretReferenceIDStringLiteral(fieldExpr, valueExpr, descriptor)
	return id, ok && id != ""
}

func secretReferenceIDStringLiteral(
	fieldExpr ast.Expr,
	valueExpr ast.Expr,
	descriptor protoreflect.MessageDescriptor,
) (string, bool) {
	if fieldExpr.Kind() != ast.SelectKind || valueExpr.Kind() != ast.LiteralKind {
		return "", false
	}
	literal, ok := valueExpr.AsLiteral().Value().(string)
	if !ok || !isSecretReferenceIDPath(resolveSelectPath(fieldExpr.AsSelect()), descriptor) {
		return "", false
	}
	return literal, true
}

func isSecretReferenceIDPath(path string, descriptor protoreflect.MessageDescriptor) bool {
	parts := strings.Split(path, ".")
	if len(parts) < 3 || parts[0] != "this" {
		return false
	}
	current := descriptor
	for i, part := range parts[1:] {
		field := current.Fields().ByName(protoreflect.Name(part))
		if field == nil {
			field = current.Fields().ByJSONName(part)
		}
		if field == nil {
			return false
		}
		if i == len(parts)-2 {
			return current.Name() == "SecretReference" && field.Name() == "id" &&
				field.Kind() == protoreflect.StringKind
		}
		if field.IsList() || field.IsMap() || field.Message() == nil {
			return false
		}
		current = field.Message()
	}
	return false
}

func (s *GenericServer[O]) validatePublicSecretReferences(ctx context.Context, current, candidate proto.Message) error {
	if candidate == nil {
		return nil
	}
	currentTenant := ""
	if current != nil {
		currentTenant = ownerTenant(current.ProtoReflect())
	}
	candidateTenant := ownerTenant(candidate.ProtoReflect())
	if candidateTenant == "" {
		candidateTenant = currentTenant
	}
	_, err := reconcilePublicSecretReferences(
		ctx,
		messageOrInvalid(current),
		candidate.ProtoReflect(),
		currentTenant,
		candidateTenant,
		s.secretLookup,
	)
	return err
}

type publicSecretReferenceInputPathsKey struct{}

// trackPublicSecretReferenceInputs records the Secret-reference paths supplied by the public
// request before an adapter merges that request into the stored private object. That distinction
// lets update validation preserve omitted, redacted references while rejecting a caller-supplied
// protected reference even when it equals the stored value.
func trackPublicSecretReferenceInputs(
	ctx context.Context,
	message proto.Message,
	mask *fieldmaskpb.FieldMask,
) context.Context {
	if _, tracked := ctx.Value(publicSecretReferenceInputPathsKey{}).(map[string]struct{}); tracked {
		return ctx
	}
	paths := make(map[string]struct{})
	if message != nil {
		reflect := message.ProtoReflect()
		collectPublicSecretReferenceInputPaths(reflect, reflect.Descriptor(), "", mask, paths)
	}
	return context.WithValue(ctx, publicSecretReferenceInputPathsKey{}, paths)
}

func collectPublicSecretReferenceInputPaths(
	message protoreflect.Message,
	rootDescriptor protoreflect.MessageDescriptor,
	fieldPath string,
	mask *fieldmaskpb.FieldMask,
	paths map[string]struct{},
) {
	if !message.IsValid() {
		return
	}
	if message.Descriptor().Name() == "SecretReference" {
		if !emptySecretReference(message) && fieldMaskIncludesPath(mask, fieldPath, rootDescriptor) {
			paths[fieldPath] = struct{}{}
		}
		return
	}

	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if field.IsMap() {
			if field.MapValue().Message() == nil || !message.Has(field) {
				continue
			}
			childPath := joinFieldPath(fieldPath, string(field.Name()))
			message.Get(field).Map().Range(func(_ protoreflect.MapKey, value protoreflect.Value) bool {
				collectPublicSecretReferenceInputPaths(value.Message(), rootDescriptor, childPath, mask, paths)
				return true
			})
			continue
		}
		if field.Message() == nil || !message.Has(field) {
			continue
		}
		childPath := joinFieldPath(fieldPath, string(field.Name()))
		if field.IsList() {
			list := message.Get(field).List()
			for index := 0; index < list.Len(); index++ {
				collectPublicSecretReferenceInputPaths(list.Get(index).Message(), rootDescriptor, childPath, mask, paths)
			}
			continue
		}
		collectPublicSecretReferenceInputPaths(message.Get(field).Message(), rootDescriptor, childPath, mask, paths)
	}
}

func joinFieldPath(parent, field string) string {
	if parent == "" {
		return field
	}
	return parent + "." + field
}

func fieldMaskIncludesPath(mask *fieldmaskpb.FieldMask, fieldPath string, descriptor protoreflect.MessageDescriptor) bool {
	if mask == nil {
		return true
	}
	for _, rawMaskPath := range mask.GetPaths() {
		maskPath := canonicalFieldMaskPath(rawMaskPath, descriptor)
		if maskPath == fieldPath || strings.HasPrefix(fieldPath, maskPath+".") || strings.HasPrefix(maskPath, fieldPath+".") {
			return true
		}
	}
	return false
}

func canonicalFieldMaskPath(path string, descriptor protoreflect.MessageDescriptor) string {
	parts := strings.Split(normalizeFieldMaskPath(path), ".")
	current := descriptor
	for i, part := range parts {
		if current == nil {
			return strings.Join(parts, ".")
		}
		field := current.Fields().ByName(protoreflect.Name(part))
		if field == nil {
			field = current.Fields().ByJSONName(part)
		}
		if field == nil {
			return strings.Join(parts, ".")
		}
		parts[i] = string(field.Name())
		if i < len(parts)-1 {
			current = field.Message()
		}
	}
	return strings.Join(parts, ".")
}

func publicSecretReferenceInputWasSupplied(ctx context.Context, fieldPath string) bool {
	paths, tracked := ctx.Value(publicSecretReferenceInputPathsKey{}).(map[string]struct{})
	if !tracked {
		return true
	}
	_, supplied := paths[fieldPath]
	return supplied
}

func messageOrInvalid(message proto.Message) protoreflect.Message {
	if message == nil {
		return nil
	}
	return message.ProtoReflect()
}

func reconcilePublicSecretReferences(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	currentTenant, candidateTenant string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	return reconcilePublicSecretReferencesAtPath(
		ctx, current, candidate, currentTenant, candidateTenant, "", lookup,
	)
}

func reconcilePublicSecretReferencesAtPath(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	currentTenant, candidateTenant, fieldPath string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	if !candidate.IsValid() {
		return false, nil
	}
	if candidate.Descriptor().Name() == "SecretReference" {
		return reconcileSecretReferenceWithNotFoundMessage(
			ctx, current, candidate,
			currentTenant, candidateTenant,
			fieldPath, lookup, publicSecretReferenceNotFoundMessageForPath(fieldPath),
		)
	}

	changed := false
	fields := candidate.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if (field.IsMap() && field.MapValue().Message() == nil) || (!field.IsMap() && field.Message() == nil) {
			continue
		}
		childPath := string(field.Name())
		if fieldPath != "" {
			childPath = fieldPath + "." + childPath
		}
		wasChanged, err := reconcileSecretReferenceField(
			ctx, current, candidate, field,
			currentTenant, candidateTenant, childPath, lookup,
		)
		if err != nil {
			return false, err
		}
		changed = changed || wasChanged
	}
	return changed, nil
}

func reconcileSecretReferenceField(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	field protoreflect.FieldDescriptor,
	currentTenant, candidateTenant, fieldPath string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	if field.IsList() {
		return reconcileSecretReferenceList(
			ctx, current, candidate, field,
			currentTenant, candidateTenant, fieldPath, lookup,
		)
	}
	if field.IsMap() {
		return reconcileSecretReferenceMap(
			ctx, current, candidate, field,
			currentTenant, candidateTenant, fieldPath, lookup,
		)
	}
	currentHas := current != nil && current.IsValid() && current.Has(field)
	candidateHas := candidate.Has(field)
	if !currentHas && !candidateHas {
		return false, nil
	}
	var currentChild protoreflect.Message
	if currentHas {
		currentChild = current.Get(field).Message()
	}
	var candidateChild protoreflect.Message
	if candidateHas {
		candidateChild = candidate.Mutable(field).Message()
	} else {
		candidateChild = candidate.NewField(field).Message()
	}
	changed, err := reconcilePublicSecretReferencesAtPath(
		ctx, currentChild, candidateChild,
		currentTenant, candidateTenant, fieldPath, lookup,
	)
	if err == nil && changed && !candidateHas {
		candidate.Set(field, protoreflect.ValueOfMessage(candidateChild))
	}
	return changed, err
}

func reconcileSecretReferenceList(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	field protoreflect.FieldDescriptor,
	currentTenant, candidateTenant, fieldPath string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	candidateList := candidate.Mutable(field).List()
	var currentList protoreflect.List
	if current != nil && current.IsValid() && current.Has(field) {
		currentList = current.Get(field).List()
	}
	initialCandidateLength := candidateList.Len()
	maxLength := initialCandidateLength
	if currentList != nil && currentList.Len() > maxLength {
		maxLength = currentList.Len()
	}
	changed := false
	for index := 0; index < maxLength; index++ {
		var currentChild protoreflect.Message
		if currentList != nil && index < currentList.Len() {
			currentChild = currentList.Get(index).Message()
		}
		if index < initialCandidateLength {
			candidateValue := candidateList.Get(index)
			wasChanged, err := reconcilePublicSecretReferencesAtPath(
				ctx, currentChild, candidateValue.Message(),
				currentTenant, candidateTenant, fieldPath, lookup,
			)
			if err != nil {
				return false, err
			}
			candidateList.Set(index, candidateValue)
			changed = changed || wasChanged
			continue
		}
		candidateValue := candidateList.NewElement()
		wasChanged, err := reconcilePublicSecretReferencesAtPath(
			ctx, currentChild, candidateValue.Message(),
			currentTenant, candidateTenant, fieldPath, lookup,
		)
		if err != nil {
			return false, err
		}
		if wasChanged {
			candidateList.Append(candidateValue)
			changed = true
		}
	}
	return changed, nil
}

func reconcileSecretReferenceMap(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	field protoreflect.FieldDescriptor,
	currentTenant, candidateTenant, fieldPath string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	candidateMap := candidate.Mutable(field).Map()
	var currentMap protoreflect.Map
	if current != nil && current.IsValid() && current.Has(field) {
		currentMap = current.Get(field).Map()
	}
	keys := []protoreflect.MapKey{}
	if currentMap != nil {
		currentMap.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
			keys = append(keys, key)
			return true
		})
	}
	candidateMap.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
		if currentMap == nil || !currentMap.Has(key) {
			keys = append(keys, key)
		}
		return true
	})
	changed := false
	for _, key := range keys {
		var currentChild protoreflect.Message
		if currentMap != nil && currentMap.Has(key) {
			currentChild = currentMap.Get(key).Message()
		}
		exists := candidateMap.Has(key)
		var candidateChild protoreflect.Message
		if exists {
			candidateChild = candidateMap.Mutable(key).Message()
		} else {
			candidateChild = candidateMap.NewValue().Message()
		}
		wasChanged, err := reconcilePublicSecretReferencesAtPath(
			ctx, currentChild, candidateChild,
			currentTenant, candidateTenant, fieldPath, lookup,
		)
		if err != nil {
			return false, err
		}
		if wasChanged {
			if !exists {
				candidateMap.Set(key, protoreflect.ValueOfMessage(candidateChild))
			}
			changed = true
		}
	}
	return changed, nil
}

func reconcileSecretReferenceWithNotFoundMessage(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	currentTenant, candidateTenant string,
	fieldPath string,
	lookup references.ReferenceLookupFunc,
	notFoundMessage string,
) (bool, error) {
	currentHas := current != nil && current.IsValid() && !emptySecretReference(current)
	candidateEmpty := emptySecretReference(candidate)
	currentProtected := false
	if currentHas {
		var err error
		currentProtected, err = secretReferenceIsProtected(
			ctx, current, currentTenant, lookup,
		)
		if err != nil {
			return false, grpcstatus.Error(grpccodes.Internal, "failed to validate stored Secret reference")
		}
	}
	if currentProtected {
		if candidateEmpty {
			proto.Reset(candidate.Interface())
			proto.Merge(candidate.Interface(), current.Interface())
			return true, nil
		}
		if proto.Equal(current.Interface(), candidate.Interface()) {
			if !publicSecretReferenceInputWasSupplied(ctx, fieldPath) {
				return false, nil
			}
		}
		return false, grpcstatus.Error(grpccodes.NotFound, notFoundMessage)
	}
	if candidateEmpty {
		return false, nil
	}

	protected, err := secretReferenceIsProtected(ctx, candidate, candidateTenant, lookup)
	if err != nil {
		switch {
		case errors.Is(err, errSecretReferenceMetadataNotFound):
			return false, grpcstatus.Error(grpccodes.NotFound, notFoundMessage)
		case errors.Is(err, errSecretReferenceMetadataAmbiguous), errors.Is(err, errSecretReferenceOutsideVisibility):
			return false, grpcstatus.Error(grpccodes.NotFound, notFoundMessage)
		default:
			return false, fmt.Errorf("failed to validate public Secret reference: %w", err)
		}
	}
	if protected {
		if currentHas && proto.Equal(current.Interface(), candidate.Interface()) {
			return false, nil
		}
		return false, grpcstatus.Error(grpccodes.NotFound, notFoundMessage)
	}
	return false, nil
}

func publicSecretReferenceNotFoundMessageForPath(path string) string {
	for _, field := range strings.Split(path, ".") {
		if field == "ssh_key" {
			return sshKeyReferenceNotFoundMessage
		}
	}
	return publicSecretReferenceNotFoundMessage
}

func emptySecretReference(reference protoreflect.Message) bool {
	if !reference.IsValid() {
		return true
	}
	fields := reference.Descriptor().Fields()
	for _, name := range []protoreflect.Name{"id", "name", "tenant", "project"} {
		field := fields.ByName(name)
		if field != nil && reference.Get(field).String() != "" {
			return false
		}
	}
	shared := fields.ByName("shared")
	return shared == nil || !reference.Get(shared).Bool()
}
