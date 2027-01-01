/*
Copyright (c) 2026 Red Hat, Inc.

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

package dao

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// userFriendlyCompileError rewrites the CEL type-checker diagnostic for a string
// used with the membership operator on a repeated enum field. Other CEL errors
// retain their existing behavior.
func (t *FilterTranslator) userFriendlyCompileError(filter string, compileErr error) error {
	if compileErr == nil {
		return nil
	}
	message := compileErr.Error()
	if strings.Count(message, "no matching overload for '@in'") != 1 || strings.Count(message, "ERROR:") != 1 {
		return compileErr
	}

	parsed, issues := t.celEnv.Parse(filter)
	if issues != nil && issues.Err() != nil {
		return compileErr
	}
	fieldPath, enumDesc, value, found := findStringEnumMembership(parsed.NativeRep().Expr(), t.thisDesc)
	if !found {
		return compileErr
	}
	values := enumValues(enumDesc, true)
	if values == "" {
		return compileErr
	}
	return fmt.Errorf("filter field '%s' requires an integer enum value, not %s; valid values are %s",
		fieldPath, strconv.Quote(value), values)
}

func findStringEnumMembership(expr ast.Expr, message protoreflect.MessageDescriptor) (
	fieldPath string, enumDesc protoreflect.EnumDescriptor, value string, found bool,
) {
	if expr == nil {
		return "", nil, "", false
	}
	switch expr.Kind() {
	case ast.CallKind:
		call := expr.AsCall()
		args := call.Args()
		if call.FunctionName() == operators.In && len(args) == 2 && args[0].Kind() == ast.LiteralKind {
			literal, ok := args[0].AsLiteral().Value().(string)
			if ok && args[1].Kind() == ast.SelectKind {
				fieldPath, enumDesc, ok := repeatedEnumField(message, args[1].AsSelect())
				if ok {
					return fieldPath, enumDesc, literal, true
				}
			}
		}
		if fieldPath, enumDesc, value, found = findStringEnumMembership(call.Target(), message); found {
			return
		}
		for _, arg := range args {
			if fieldPath, enumDesc, value, found = findStringEnumMembership(arg, message); found {
				return
			}
		}
	case ast.SelectKind:
		return findStringEnumMembership(expr.AsSelect().Operand(), message)
	case ast.ListKind:
		for _, element := range expr.AsList().Elements() {
			if fieldPath, enumDesc, value, found = findStringEnumMembership(element, message); found {
				return
			}
		}
	case ast.MapKind:
		for _, entry := range expr.AsMap().Entries() {
			if entry.Kind() != ast.MapEntryKind {
				continue
			}
			mapEntry := entry.AsMapEntry()
			if fieldPath, enumDesc, value, found = findStringEnumMembership(mapEntry.Key(), message); found {
				return
			}
			if fieldPath, enumDesc, value, found = findStringEnumMembership(mapEntry.Value(), message); found {
				return
			}
		}
	case ast.StructKind:
		for _, field := range expr.AsStruct().Fields() {
			if field.Kind() != ast.StructFieldKind {
				continue
			}
			if fieldPath, enumDesc, value, found = findStringEnumMembership(field.AsStructField().Value(), message); found {
				return
			}
		}
	case ast.ComprehensionKind:
		comprehension := expr.AsComprehension()
		for _, child := range []ast.Expr{
			comprehension.IterRange(), comprehension.AccuInit(), comprehension.LoopCondition(),
			comprehension.LoopStep(), comprehension.Result(),
		} {
			if fieldPath, enumDesc, value, found = findStringEnumMembership(child, message); found {
				return
			}
		}
	}
	return "", nil, "", false
}

func repeatedEnumField(message protoreflect.MessageDescriptor, expr ast.SelectExpr) (
	fieldPath string, enumDesc protoreflect.EnumDescriptor, found bool,
) {
	fields := []string{expr.FieldName()}
	operand := expr.Operand()
	for operand != nil && operand.Kind() == ast.SelectKind {
		selectExpr := operand.AsSelect()
		fields = append(fields, selectExpr.FieldName())
		operand = selectExpr.Operand()
	}
	if operand == nil || operand.Kind() != ast.IdentKind || operand.AsIdent() != "this" || len(fields) == 0 {
		return "", nil, false
	}

	current := message
	for i := len(fields) - 1; i >= 0; i-- {
		field := current.Fields().ByName(protoreflect.Name(fields[i]))
		if field == nil {
			return "", nil, false
		}
		if i == 0 {
			if !field.IsList() || field.Kind() != protoreflect.EnumKind {
				return "", nil, false
			}
			reversed := make([]string, len(fields))
			for j, name := range fields {
				reversed[len(fields)-j-1] = name
			}
			return strings.Join(reversed, "."), field.Enum(), true
		}
		if field.Kind() != protoreflect.MessageKind || field.Message() == nil {
			return "", nil, false
		}
		current = field.Message()
	}
	return "", nil, false
}

func selectFieldPath(expr ast.SelectExpr) string {
	fields := []string{expr.FieldName()}
	operand := expr.Operand()
	for operand != nil && operand.Kind() == ast.SelectKind {
		selectExpr := operand.AsSelect()
		fields = append(fields, selectExpr.FieldName())
		operand = selectExpr.Operand()
	}
	for left, right := 0, len(fields)-1; left < right; left, right = left+1, right-1 {
		fields[left], fields[right] = fields[right], fields[left]
	}
	return strings.Join(fields, ".")
}

func enumFieldLabel(field filterTranslatorResult) string {
	if field.enumFieldPath != "" {
		return field.enumFieldPath
	}
	if field.enumDesc != nil {
		return string(field.enumDesc.Name())
	}
	return "enum field"
}

func invalidEnumValueError(field filterTranslatorResult, value int64) error {
	message := fmt.Sprintf("invalid enum value %d for field '%s'", value, enumFieldLabel(field))
	values := enumValues(field.enumDesc, field.kind == filterTranslatorJsonArrayKind)
	if values != "" {
		message += "; valid values are " + values
	}
	return errors.New(message)
}

func enumMembershipTypeError(field, key filterTranslatorResult) error {
	if key.kind == filterTranslatorNumericKind {
		return fmt.Errorf("membership of enum field '%s' requires a literal integer value", enumFieldLabel(field))
	}
	message := fmt.Sprintf("filter field '%s' requires an integer enum value", enumFieldLabel(field))
	if key.hasStringValue {
		message += ", not " + strconv.Quote(key.stringValue)
	}
	values := enumValues(field.enumDesc, true)
	if values != "" {
		message += "; valid values are " + values
	}
	return errors.New(message)
}

func enumValues(enumDesc protoreflect.EnumDescriptor, skipZero bool) string {
	if enumDesc == nil {
		return ""
	}
	values := make([]string, 0, enumDesc.Values().Len())
	seen := make(map[protoreflect.EnumNumber]struct{}, enumDesc.Values().Len())
	for i := 0; i < enumDesc.Values().Len(); i++ {
		value := enumDesc.Values().Get(i)
		if skipZero && value.Number() == 0 {
			continue
		}
		if _, ok := seen[value.Number()]; ok {
			continue
		}
		seen[value.Number()] = struct{}{}
		values = append(values, fmt.Sprintf("%d (%s)", value.Number(), value.Name()))
	}
	return strings.Join(values, ", ")
}
