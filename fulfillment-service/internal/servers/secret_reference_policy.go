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

	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/osac-project/osac/fulfillment-service/internal/references"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const publicSecretReferenceNotFoundMessage = "Secret was not found or is not visible in the selected project."

func (s *GenericServer[O]) filtersProtectedSecretReference(ctx context.Context, filter string) (bool, error) {
	id, ok := exactSecretReferenceIDFilter(filter, s.filterDesc)
	if !ok {
		return false, nil
	}

	reference := privatev1.SecretReference_builder{Id: id}.Build()
	protected, err := secretReferenceIsProtected(ctx, reference.ProtoReflect(), "", "", s.secretLookup)
	if errors.Is(err, errSecretReferenceMetadataNotFound) ||
		errors.Is(err, errSecretReferenceMetadataAmbiguous) ||
		errors.Is(err, errSecretReferenceOutsideVisibility) {
		return true, nil
	}
	return protected, err
}

func exactSecretReferenceIDFilter(filter string, descriptor protoreflect.MessageDescriptor) (string, bool) {
	if filter == "" || descriptor == nil {
		return "", false
	}

	parsed, issues := celSyntaxEnv.Parse(filter)
	if issues != nil && issues.Err() != nil {
		return "", false
	}
	root := ast.NavigateAST(parsed.NativeRep())
	if root.Kind() != ast.CallKind || root.AsCall().FunctionName() != operators.Equals {
		return "", false
	}
	args := root.AsCall().Args()
	if len(args) != 2 {
		return "", false
	}
	for _, pair := range [][2]ast.Expr{{args[0], args[1]}, {args[1], args[0]}} {
		id, ok := secretReferenceIDLiteral(pair[0], pair[1], descriptor)
		if ok {
			return id, true
		}
	}
	return "", false
}

func secretReferenceIDLiteral(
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
	currentTenant, currentProject := "", ""
	if current != nil {
		currentTenant = ownerTenant(current.ProtoReflect())
		currentProject = ownerProject(current.ProtoReflect())
	}
	candidateTenant := ownerTenant(candidate.ProtoReflect())
	candidateProject := ownerProject(candidate.ProtoReflect())
	if candidateTenant == "" {
		candidateTenant = currentTenant
	}
	if candidateProject == "" {
		candidateProject = currentProject
	}
	_, err := reconcilePublicSecretReferences(
		ctx,
		messageOrInvalid(current),
		candidate.ProtoReflect(),
		currentTenant,
		currentProject,
		candidateTenant,
		candidateProject,
		s.secretLookup,
	)
	return err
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
	currentTenant, currentProject string,
	candidateTenant, candidateProject string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	if !candidate.IsValid() {
		return false, nil
	}
	if candidate.Descriptor().Name() == "SecretReference" {
		return reconcileSecretReference(
			ctx, current, candidate,
			currentTenant, currentProject,
			candidateTenant, candidateProject,
			lookup,
		)
	}

	changed := false
	fields := candidate.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if (field.IsMap() && field.MapValue().Message() == nil) || (!field.IsMap() && field.Message() == nil) {
			continue
		}
		wasChanged, err := reconcileSecretReferenceField(
			ctx, current, candidate, field,
			currentTenant, currentProject, candidateTenant, candidateProject, lookup,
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
	currentTenant, currentProject string,
	candidateTenant, candidateProject string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	if field.IsList() {
		return reconcileSecretReferenceList(
			ctx, current, candidate, field,
			currentTenant, currentProject, candidateTenant, candidateProject, lookup,
		)
	}
	if field.IsMap() {
		return reconcileSecretReferenceMap(
			ctx, current, candidate, field,
			currentTenant, currentProject, candidateTenant, candidateProject, lookup,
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
	changed, err := reconcilePublicSecretReferences(
		ctx, currentChild, candidateChild,
		currentTenant, currentProject, candidateTenant, candidateProject, lookup,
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
	currentTenant, currentProject string,
	candidateTenant, candidateProject string,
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
			wasChanged, err := reconcilePublicSecretReferences(
				ctx, currentChild, candidateValue.Message(),
				currentTenant, currentProject, candidateTenant, candidateProject, lookup,
			)
			if err != nil {
				return false, err
			}
			candidateList.Set(index, candidateValue)
			changed = changed || wasChanged
			continue
		}
		candidateValue := candidateList.NewElement()
		wasChanged, err := reconcilePublicSecretReferences(
			ctx, currentChild, candidateValue.Message(),
			currentTenant, currentProject, candidateTenant, candidateProject, lookup,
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
	currentTenant, currentProject string,
	candidateTenant, candidateProject string,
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
		wasChanged, err := reconcilePublicSecretReferences(
			ctx, currentChild, candidateChild,
			currentTenant, currentProject, candidateTenant, candidateProject, lookup,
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

func reconcileSecretReference(
	ctx context.Context,
	current protoreflect.Message,
	candidate protoreflect.Message,
	currentTenant, currentProject string,
	candidateTenant, candidateProject string,
	lookup references.ReferenceLookupFunc,
) (bool, error) {
	currentHas := current != nil && current.IsValid() && !emptySecretReference(current)
	candidateEmpty := emptySecretReference(candidate)
	currentProtected := false
	if currentHas {
		var err error
		currentProtected, err = secretReferenceIsProtected(
			ctx, current, currentTenant, currentProject, lookup,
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
			return false, nil
		}
		return false, grpcstatus.Error(grpccodes.NotFound, publicSecretReferenceNotFoundMessage)
	}
	if candidateEmpty {
		return false, nil
	}

	protected, err := secretReferenceIsProtected(ctx, candidate, candidateTenant, candidateProject, lookup)
	if err != nil {
		switch {
		case errors.Is(err, errSecretReferenceMetadataNotFound):
			return false, nil
		case errors.Is(err, errSecretReferenceMetadataAmbiguous), errors.Is(err, errSecretReferenceOutsideVisibility):
			return false, grpcstatus.Error(grpccodes.NotFound, publicSecretReferenceNotFoundMessage)
		default:
			return false, fmt.Errorf("failed to validate public Secret reference: %w", err)
		}
	}
	if protected {
		if currentHas && proto.Equal(current.Interface(), candidate.Interface()) {
			return false, nil
		}
		return false, grpcstatus.Error(grpccodes.NotFound, publicSecretReferenceNotFoundMessage)
	}
	return false, nil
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
