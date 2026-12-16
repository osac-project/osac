/*
Copyright (c) 2025 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package dao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"strings"
	"unicode"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/ast"
	"github.com/google/cel-go/common/operators"
	"github.com/google/cel-go/common/types/ref"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	metadatautil "github.com/osac-project/osac/fulfillment-service/internal/metadata"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// FilterTranslatorBuilder contains the data and logic needed to create a filter translator. Don't create instances of
// this type directly, use the NewTranslationBuilder function instead.
type FilterTranslatorBuilder struct {
	logger   *slog.Logger
	thisDesc protoreflect.MessageDescriptor
}

// FilterTranslator knows how to translate filter expressions into SQL where clauses.
type FilterTranslator struct {
	logger    *slog.Logger
	tsDesc    protoreflect.MessageDescriptor
	thisDesc  protoreflect.MessageDescriptor
	isProject bool
	isPublic  bool
	celEnv    *cel.Env
}

// filterTranslation holds state for one translation; FilterTranslator is shared by requests.
type filterTranslation struct {
	*FilterTranslator
	baseArgs    int
	args        []any
	sourceInfo  *ast.SourceInfo
	variables   map[string]filterTranslatorResult
	existsDepth int
}

// filterTranslatorResultKind is the type of the result inferred during the translation process.
type filterTranslatorResultKind int

const (
	filterTranslatorNullType filterTranslatorResultKind = iota
	filterTranslatorBooleanKind
	filterTranslatorNumericKind
	filterTranslatorTimeKind
	filterTranslatorStringKind
	filterTranslatorThisKind
	filterTranslatorMdKind
	filterTranslatorJsonKind
	filterTranslatorMapKind
	filterTranslatorJsonArrayKind
	filterTranslatorLtreeKind
)

// String returns a string representation of the translator result type.
func (t filterTranslatorResultKind) String() string {
	switch t {
	case filterTranslatorNullType:
		return "null"
	case filterTranslatorBooleanKind:
		return "boolean"
	case filterTranslatorNumericKind:
		return "numeric"
	case filterTranslatorStringKind:
		return "string"
	case filterTranslatorTimeKind:
		return "time"
	case filterTranslatorThisKind:
		return "this"
	case filterTranslatorMdKind:
		return "metadata"
	case filterTranslatorJsonKind:
		return "json"
	case filterTranslatorMapKind:
		return "map"
	case filterTranslatorJsonArrayKind:
		return "json_array"
	case filterTranslatorLtreeKind:
		return "ltree"
	default:
		return fmt.Sprintf("unknown:%d", t)
	}
}

// filterTranslatorResult is the intermediate result of the translation process.
type filterTranslatorResult struct {
	// sql is the SQL text.
	sql string

	// precedence is the precedence of the operator used at the top of the translation. This is used to decide if
	// it is necessary to put parenthesis around the text to use it in larger translations.
	//
	// Note that this is the precedence of SQL operators, not of CEL operators.
	precedence int

	// kind is the type of the result.
	kind filterTranslatorResultKind

	// desc describes a JSON message, or the element type of a repeated message field.
	desc protoreflect.MessageDescriptor

	// enumDesc is the descriptor of the enum type. Set when the result is an enum field extracted from JSON.
	enumDesc protoreflect.EnumDescriptor

	// mapIndexOperand is the SQL for the map operand, if this is a map index result.
	mapIndexOperand string

	// mapRawOperand is the unsanitized SQL for a metadata map, used by literal-key filters to keep the indexed column.
	mapRawOperand string

	// mapIndexKey is the map key, if this is a map index result.
	mapIndexKey string

	// stringValue is the original literal value for strings, if available.
	stringValue string

	// hasStringValue indicates if stringValue is present.
	hasStringValue bool

	// intValue is the original literal value for integers, if available.
	intValue int64

	// hasIntValue indicates if intValue is present.
	hasIntValue bool
}

// Precendes of operators in the SQL language.
const (
	filterTranslatorMaxPrecedence            = math.MaxInt
	filterTranslatorMultiplicativePrecedence = 8
	filterTranslatorAdditivePrecedence       = 7
	filterTranslatorIsPrecedence             = 6
	filterTranslatorOtherPrecedence          = 5
	filterTranslatorInPrecedence             = 4
	filterTranslatorComparisonPrecedence     = 3
	filterTranslatorNotPrecedence            = 2
	filterTranslatorAndPrecedence            = 1
	filterTranslatorOrPrecedence             = 0
)

// binaryOpInfo describes a simple binary operator that maps directly to a SQL operator.
type binaryOpInfo struct {
	sql         string
	precedence  int
	inheritKind bool // true = result kind inherited from left operand; false = BooleanKind
}

// binaryOps maps CEL operator names to their SQL equivalents for all operators that don't
// require special-case logic (everything except Equals and NotEquals).
var binaryOps = map[string]binaryOpInfo{
	operators.Add:           {"+", filterTranslatorAdditivePrecedence, true},
	operators.Subtract:      {"-", filterTranslatorAdditivePrecedence, true},
	operators.Multiply:      {"*", filterTranslatorMultiplicativePrecedence, true},
	operators.Divide:        {"/", filterTranslatorMultiplicativePrecedence, true},
	operators.Modulo:        {"%", filterTranslatorMultiplicativePrecedence, true},
	operators.Greater:       {">", filterTranslatorComparisonPrecedence, false},
	operators.GreaterEquals: {">=", filterTranslatorComparisonPrecedence, false},
	operators.Less:          {"<", filterTranslatorComparisonPrecedence, false},
	operators.LessEquals:    {"<=", filterTranslatorComparisonPrecedence, false},
	operators.LogicalAnd:    {"and", filterTranslatorAndPrecedence, false},
	operators.LogicalOr:     {"or", filterTranslatorOrPrecedence, false},
}

// NewFilterTranslator creates a object that knows how to translate filter expressions into SQL where statements.
func NewFilterTranslator() *FilterTranslatorBuilder {
	return &FilterTranslatorBuilder{}
}

// SetLogger sets the logger that will be used by the translator. This is mandatory.
func (b *FilterTranslatorBuilder) SetLogger(value *slog.Logger) *FilterTranslatorBuilder {
	b.logger = value
	return b
}

// SetDescriptor sets the protobuf message descriptor of the object type that will be filtered. This is mandatory.
// The descriptor defines the CEL type of the 'this' variable, so only fields present on that message (and its
// nested messages) can appear in filter expressions. Callers that expose a public API over private storage must
// pass the public message descriptor here so that private-only fields are rejected at compile time.
//
// SECURITY: this is the sole enforcement point for the filter-oracle boundary between public and private data.
// Role permissions gate the gRPC method independently of CEL
// filter expression content — so there is no defense-in-depth layer behind this check. Every public-fronted
// server over private storage must ultimately configure this with the public descriptor.
func (b *FilterTranslatorBuilder) SetDescriptor(value protoreflect.MessageDescriptor) *FilterTranslatorBuilder {
	b.thisDesc = value
	return b
}

// Build uses the data stored in the builder to create and configure a new filter translator.
func (b *FilterTranslatorBuilder) Build() (result *FilterTranslator, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.thisDesc == nil {
		err = errors.New("descriptor is mandatory")
		return
	}

	// Get the descriptors of well known types:
	var tsTempl *timestamppb.Timestamp
	tsDesc := tsTempl.ProtoReflect().Descriptor()

	// A message is project-shaped if it is either the public or the private Project message: both configure the
	// translator with their own descriptor depending on which server (public or private) built it.
	publicProjectDesc := (*publicv1.Project)(nil).ProtoReflect().Descriptor()
	privateProjectDesc := (*privatev1.Project)(nil).ProtoReflect().Descriptor()
	isProject := b.thisDesc == publicProjectDesc || b.thisDesc == privateProjectDesc

	// Create the CEL environment:
	celEnv, err := b.createCelEnv()
	if err != nil {
		err = fmt.Errorf("failed to create CEL environment")
		return
	}

	// Create and populate the object:
	result = &FilterTranslator{
		logger:    b.logger,
		tsDesc:    tsDesc,
		thisDesc:  b.thisDesc,
		isProject: isProject,
		isPublic:  b.thisDesc.ParentFile().Package() == "osac.public.v1",
		celEnv:    celEnv,
	}
	return
}

func (b *FilterTranslatorBuilder) createCelEnv() (result *cel.Env, err error) {
	var options []cel.EnvOption

	// Declare the object type:
	options = append(options, cel.Types(dynamicpb.NewMessage(b.thisDesc)))

	// Declare the object variable:
	thisType := cel.ObjectType(string(b.thisDesc.FullName()))
	options = append(options, cel.Variable("this", thisType))

	// Declare the current date:
	options = append(options, cel.Variable("now", cel.TimestampType))
	options = append(options, cel.EnableMacroCallTracking())

	// Create the CEL environment:
	result, err = cel.NewEnv(options...)
	return
}

// Translate converts a filter to SQL and bound arguments, starting after baseArgs existing arguments.
func (t *FilterTranslator) Translate(ctx context.Context, filter string, baseArgs int) (sql string, args []any, err error) {
	tree, issues := t.celEnv.Compile(filter)
	if issues != nil {
		err = issues.Err()
		if err != nil {
			return
		}
	}
	expr := tree.NativeRep().Expr()
	if t.isPublic && ContainsReservedMetadataReference(expr) {
		err = errors.New("filter references reserved metadata key")
		return
	}
	// Leave dynamically typed expressions to the existing lowering rules.
	switch tree.OutputType().Kind() {
	case cel.BoolKind, cel.DynKind, cel.AnyKind:
	default:
		return "", nil, &ErrValidation{Reason: fmt.Sprintf("filter must return a Boolean, got %s", tree.OutputType())}
	}
	translation := &filterTranslation{FilterTranslator: t, baseArgs: baseArgs, sourceInfo: tree.NativeRep().SourceInfo()}
	result, err := translation.translate(expr)
	if err != nil {
		return
	}
	sql = result.sql
	args = translation.args
	return
}

func (t *filterTranslation) translate(expr ast.Expr) (result filterTranslatorResult, err error) {
	switch expr.Kind() {
	case ast.CallKind:
		result, err = t.translateCall(expr.AsCall())
	case ast.ComprehensionKind:
		result, err = t.translateExists(expr)
	case ast.IdentKind:
		result, err = t.translateIdent(expr.AsIdent())
	case ast.LiteralKind:
		result, err = t.translateLiteral(expr.AsLiteral())
	case ast.SelectKind:
		result, err = t.translateSelectField(expr.AsSelect())
	default:
		err = fmt.Errorf("unsupported expression kind %d", expr.Kind())
		return
	}
	return
}

// translateExists handles only CEL's standard exists macro, not arbitrary folds.
// Read the predicate from the checked expansion: macro source arguments can
// contain placeholders for nested macros rather than their expanded expressions.
func (t *filterTranslation) translateExists(expr ast.Expr) (filterTranslatorResult, error) {
	macro, ok := t.sourceInfo.GetMacroCall(expr.ID())
	if !ok || macro.Kind() != ast.CallKind || macro.AsCall().FunctionName() != "exists" {
		return filterTranslatorResult{}, errors.New("only the exists comprehension is supported")
	}
	comprehension := expr.AsComprehension()
	array, err := t.translate(comprehension.IterRange())
	if err != nil {
		return filterTranslatorResult{}, err
	}
	if array.kind != filterTranslatorJsonArrayKind || array.desc == nil {
		return filterTranslatorResult{}, errors.New("exists is supported only on repeated message fields")
	}

	// Copy the lexical scope so nested/shadowed variables cannot leak into a
	// sibling expression. SQL aliases are generated, never taken from CEL input.
	scope := *t
	scope.variables = maps.Clone(t.variables)
	if scope.variables == nil {
		scope.variables = make(map[string]filterTranslatorResult)
	}
	alias := fmt.Sprintf("cel_element_%d", t.existsDepth)
	scope.existsDepth++
	scope.variables[comprehension.IterVar()] = filterTranslatorResult{
		sql:        alias + ".value",
		kind:       filterTranslatorJsonKind,
		desc:       array.desc,
		precedence: filterTranslatorMaxPrecedence,
	}
	// The standard exists expansion folds accumulator || predicate.
	predicate, err := scope.translate(comprehension.LoopStep().AsCall().Args()[1])
	if err != nil {
		return filterTranslatorResult{}, err
	}
	t.args = scope.args
	return filterTranslatorResult{
		sql: fmt.Sprintf("exists (select 1 from jsonb_array_elements(%s) as %s(value) where %s)",
			array.sql, alias, predicate.sql),
		kind:       filterTranslatorBooleanKind,
		precedence: filterTranslatorMaxPrecedence,
	}, nil
}

func (t *filterTranslation) translateCall(expr ast.CallExpr) (result filterTranslatorResult, err error) {
	funcName := expr.FunctionName()
	funcArgs := expr.Args()
	switch funcName {
	case operators.Add,
		operators.Subtract,
		operators.Multiply,
		operators.Divide,
		operators.Modulo,
		operators.Equals,
		operators.NotEquals,
		operators.Greater,
		operators.GreaterEquals,
		operators.Less,
		operators.LessEquals,
		operators.LogicalAnd,
		operators.LogicalOr:
		if len(funcArgs) != 2 {
			err = fmt.Errorf(
				"expected exactly two arguments for operator '%s' but got %d",
				funcName, len(funcArgs),
			)
			return
		}
		result, err = t.translateBinary(funcName, funcArgs[0], funcArgs[1])
	case operators.LogicalNot:
		result, err = t.translateNot(funcArgs[0])
	case operators.In:
		result, err = t.translateIn(funcArgs)
	case operators.Index:
		result, err = t.translateIndex(funcArgs)
	case "contains":
		if len(funcArgs) != 1 {
			err = fmt.Errorf(
				"expected exactly one argument for function '%s' but got %d",
				funcName, len(funcArgs),
			)
			return
		}
		result, err = t.translateToLike(funcName, expr.Target(), funcArgs[0], "%", "%")
	case "startsWith":
		if len(funcArgs) != 1 {
			err = fmt.Errorf(
				"expected exactly one argument for function '%s' but got %d",
				funcName, len(funcArgs),
			)
			return
		}
		result, err = t.translateToLike(funcName, expr.Target(), funcArgs[0], "", "%")
	case "endsWith":
		if len(funcArgs) != 1 {
			err = fmt.Errorf(
				"expected exactly one argument for function '%s' but got %d",
				funcName, len(funcArgs),
			)
			return
		}
		result, err = t.translateToLike(funcName, expr.Target(), funcArgs[0], "%", "")
	case "size":
		if len(funcArgs) != 0 {
			err = fmt.Errorf(
				"expected no arguments for function '%s' but got %d",
				funcName, len(funcArgs),
			)
			return
		}
		targetTr, targetErr := t.translate(expr.Target())
		if targetErr != nil {
			err = targetErr
			return
		}
		if targetTr.kind != filterTranslatorJsonArrayKind {
			err = fmt.Errorf("function '%s' isn't supported for field of kind '%s'", funcName, targetTr.kind)
			return
		}
		result.sql = fmt.Sprintf("coalesce(jsonb_array_length(%s), 0)", targetTr.sql)
		result.kind = filterTranslatorNumericKind
		result.precedence = filterTranslatorMaxPrecedence
	default:
		err = fmt.Errorf("function '%s' isn't supported", funcName)
		return
	}
	return
}

func (t *filterTranslation) translateBinary(name string, left, right ast.Expr) (result filterTranslatorResult, err error) {
	leftTr, err := t.translate(left)
	if err != nil {
		return
	}
	rightTr, err := t.translate(right)
	if err != nil {
		return
	}
	switch name {
	case operators.Equals:
		return t.translateEquals(leftTr, rightTr)
	case operators.NotEquals:
		return t.translateNotEquals(leftTr, rightTr)
	default:
		op, ok := binaryOps[name]
		if !ok {
			err = fmt.Errorf("unsupported operator '%s'", name)
			return
		}
		resultKind := filterTranslatorBooleanKind
		if op.inheritKind {
			resultKind = leftTr.kind
		}
		return assembleBinarySQL(leftTr, rightTr, op.sql, op.precedence, resultKind), nil
	}
}

// translateEquals handles the CEL == operator, including null-swap and map-index equality.
func (t *FilterTranslator) translateEquals(leftTr, rightTr filterTranslatorResult) (result filterTranslatorResult, err error) {
	// If one of the sides is a null expression then we swap sides so that the null is always on the right,
	// as that way we can convert it to 'is null'.
	if leftTr.kind == filterTranslatorNullType {
		leftTr, rightTr = rightTr, leftTr
	}
	if rightTr.kind == filterTranslatorNullType {
		return assembleBinarySQL(leftTr, rightTr, "is", filterTranslatorIsPrecedence, filterTranslatorBooleanKind), nil
	}
	if leftTr.mapIndexOperand != "" && rightTr.hasStringValue {
		result.sql, err = t.translateMapEquals(leftTr.mapIndexOperand, leftTr.mapIndexKey, rightTr.stringValue)
		if err != nil {
			return
		}
		result.precedence = filterTranslatorComparisonPrecedence
		result.kind = filterTranslatorBooleanKind
		return
	}
	if rightTr.mapIndexOperand != "" && leftTr.hasStringValue {
		result.sql, err = t.translateMapEquals(rightTr.mapIndexOperand, rightTr.mapIndexKey, leftTr.stringValue)
		if err != nil {
			return
		}
		result.precedence = filterTranslatorComparisonPrecedence
		result.kind = filterTranslatorBooleanKind
		return
	}
	result, err = t.translateEnumEquals(leftTr, rightTr)
	if err != nil || result.sql != "" {
		return
	}
	return assembleBinarySQL(leftTr, rightTr, "=", filterTranslatorComparisonPrecedence, filterTranslatorBooleanKind), nil
}

// translateNotEquals handles the CEL != operator, including null-swap and map-index inequality.
func (t *FilterTranslator) translateNotEquals(leftTr, rightTr filterTranslatorResult) (result filterTranslatorResult, err error) {
	// If one of the sides is a null expression then we swap sides so that the null is always on the right,
	// as that way we can convert it to 'is not null'.
	if leftTr.kind == filterTranslatorNullType {
		leftTr, rightTr = rightTr, leftTr
	}
	if rightTr.kind == filterTranslatorNullType {
		return assembleBinarySQL(leftTr, rightTr, "is not", filterTranslatorIsPrecedence, filterTranslatorBooleanKind), nil
	}
	if leftTr.mapIndexOperand != "" && rightTr.hasStringValue {
		result.sql, err = t.translateMapNotEquals(leftTr.mapIndexOperand, leftTr.mapIndexKey, rightTr.stringValue)
		if err != nil {
			return
		}
		result.precedence = filterTranslatorComparisonPrecedence
		result.kind = filterTranslatorBooleanKind
		return
	}
	if rightTr.mapIndexOperand != "" && leftTr.hasStringValue {
		result.sql, err = t.translateMapNotEquals(rightTr.mapIndexOperand, rightTr.mapIndexKey, leftTr.stringValue)
		if err != nil {
			return
		}
		result.precedence = filterTranslatorComparisonPrecedence
		result.kind = filterTranslatorBooleanKind
		return
	}
	result, err = t.translateEnumNotEquals(leftTr, rightTr)
	if err != nil || result.sql != "" {
		return
	}
	return assembleBinarySQL(leftTr, rightTr, "!=", filterTranslatorComparisonPrecedence, filterTranslatorBooleanKind), nil
}

// assembleBinarySQL wraps left and right operands with parentheses as needed and joins them
// with the given SQL operator.
func assembleBinarySQL(leftTr, rightTr filterTranslatorResult, operatorSQL string, precedence int, kind filterTranslatorResultKind) filterTranslatorResult {
	var buffer bytes.Buffer
	if leftTr.precedence < precedence {
		buffer.WriteString("(")
		buffer.WriteString(leftTr.sql)
		buffer.WriteString(")")
	} else {
		buffer.WriteString(leftTr.sql)
	}
	buffer.WriteString(" ")
	buffer.WriteString(operatorSQL)
	buffer.WriteString(" ")
	if rightTr.precedence < precedence {
		buffer.WriteString("(")
		buffer.WriteString(rightTr.sql)
		buffer.WriteString(")")
	} else {
		buffer.WriteString(rightTr.sql)
	}
	return filterTranslatorResult{
		sql:        buffer.String(),
		precedence: precedence,
		kind:       kind,
	}
}

func (t *filterTranslation) translateNot(value ast.Expr) (result filterTranslatorResult, err error) {
	valueTr, err := t.translate(value)
	if err != nil {
		return
	}
	var buffer bytes.Buffer
	buffer.WriteString("not ")
	if valueTr.precedence < filterTranslatorNotPrecedence {
		buffer.WriteString("(")
		buffer.WriteString(valueTr.sql)
		buffer.WriteString(")")
	} else {
		buffer.WriteString(valueTr.sql)
	}
	result.sql = buffer.String()
	result.precedence = filterTranslatorNotPrecedence
	result.kind = filterTranslatorBooleanKind
	return
}

func (t *filterTranslation) translateIdent(name string) (result filterTranslatorResult, err error) {
	if variable, ok := t.variables[name]; ok {
		return variable, nil
	}
	switch name {
	case "this":
		result.sql = ""
		result.kind = filterTranslatorThisKind
	case "now":
		result.sql = "now()"
		result.kind = filterTranslatorTimeKind
	default:
		err = fmt.Errorf("unknown identifier '%s'", name)
		return
	}
	result.precedence = filterTranslatorMaxPrecedence
	return
}

func (t *FilterTranslator) translateLiteral(value ref.Val) (result filterTranslatorResult, err error) {
	switch value := value.Value().(type) {
	case structpb.NullValue:
		result.sql = "null"
		result.kind = filterTranslatorNullType
	case bool:
		result.sql = fmt.Sprintf("%v", value)
		result.kind = filterTranslatorBooleanKind
	case int64:
		result.sql = fmt.Sprintf("%d", value)
		result.kind = filterTranslatorNumericKind
		result.intValue = value
		result.hasIntValue = true
	case string:
		text, escaped := t.translateString(value, "")
		if escaped {
			result.sql = "e'" + text + "'"
		} else {
			result.sql = "'" + text + "'"
		}
		result.kind = filterTranslatorStringKind
		result.stringValue = value
		result.hasStringValue = true
	default:
		err = fmt.Errorf("unknown literal type '%T'", value)
	}
	result.precedence = filterTranslatorMaxPrecedence
	return
}

// translateString translates the given string. If special is not empty then it is interpreted as an addition set of
// special characters that need to be escaped. This is intended for the creation of patterns for the 'like' operator,
// where it is necessary to escape the '%' and '_' characters. It returns the translated text, and a flag indicating if
// that text contains escape sequences that require the 'e' prefix.
func (t *FilterTranslator) translateString(value, special string) (text string, escaped bool) {
	var buffer bytes.Buffer
	buffer.Grow(len(value))
	if special != "" {
		// E-string syntax doubles backslashes; decide it first.
		escaped = strings.ContainsFunc(value, func(r rune) bool {
			return r == '\\' || r == '\'' || !unicode.IsPrint(r) || r > unicode.MaxASCII
		})
	}
	for _, r := range value {
		if r == '\\' {
			buffer.WriteString(`\\`)
			if special != "" {
				buffer.WriteString(`\\`)
			}
			escaped = true
		} else if strings.ContainsRune(special, r) {
			if escaped {
				buffer.WriteRune('\\')
			}
			buffer.WriteRune('\\')
			buffer.WriteRune(r)
		} else if r == '\'' {
			buffer.WriteString("\\'")
			escaped = true
		} else if r == '\n' {
			buffer.WriteString("\\n")
			escaped = true
		} else if r == '\t' {
			buffer.WriteString("\\t")
			escaped = true
		} else if unicode.IsPrint(r) && r <= unicode.MaxASCII {
			buffer.WriteRune(r)
		} else if r < math.MaxUint16 {
			fmt.Fprintf(&buffer, "\\u%04x", r)
			escaped = true
		} else {
			fmt.Fprintf(&buffer, "\\U%08x", r)
			escaped = true
		}
	}
	text = buffer.String()
	return
}

func (t *filterTranslation) translateIn(args []ast.Expr) (result filterTranslatorResult, err error) {
	key := args[0]
	values := args[1]
	switch values.Kind() {
	case ast.ListKind:
		result, err = t.translateInList(key, values.AsList())
	case ast.SelectKind:
		result, err = t.translateInField(key, values.AsSelect())
	default:
		err = fmt.Errorf("second argument of the 'in' operator must be a list or a select expression")
		return
	}
	return
}

func (t *filterTranslation) translateIndex(args []ast.Expr) (result filterTranslatorResult, err error) {
	if len(args) != 2 {
		err = fmt.Errorf("expected exactly two arguments for index but got %d", len(args))
		return
	}
	targetTr, err := t.translate(args[0])
	if err != nil {
		return
	}
	if args[1].Kind() != ast.LiteralKind {
		err = fmt.Errorf("index must be a literal string")
		return
	}
	keyLiteral := args[1].AsLiteral()
	keyValue, ok := keyLiteral.Value().(string)
	if !ok {
		err = fmt.Errorf("index must be a literal string")
		return
	}
	mapOperand := targetTr.sql
	if targetTr.mapRawOperand != "" {
		mapOperand = targetTr.mapRawOperand
	}
	keyText, keyEscaped := t.translateString(keyValue, "")
	var keySql string
	if keyEscaped {
		keySql = "e'" + keyText + "'"
	} else {
		keySql = "'" + keyText + "'"
	}
	switch targetTr.kind {
	case filterTranslatorMapKind:
		result.sql = fmt.Sprintf("%s->>%s", mapOperand, keySql)
		result.kind = filterTranslatorStringKind
		result.precedence = filterTranslatorMaxPrecedence
		result.mapIndexOperand = mapOperand
		result.mapIndexKey = keyValue
	default:
		err = fmt.Errorf("index of kind '%s' isn't supported", targetTr.kind)
	}
	return
}

func (t *FilterTranslator) translateMapEquals(operand, key, value string) (string, error) {
	data, err := json.Marshal(map[string]string{
		key: value,
	})
	if err != nil {
		return "", err
	}
	text, escaped := t.translateString(string(data), "")
	if escaped {
		return fmt.Sprintf("%s @> e'%s'", operand, text), nil
	}
	return fmt.Sprintf("%s @> '%s'", operand, text), nil
}

func (t *FilterTranslator) translateMapNotEquals(operand, key, value string) (string, error) {
	existsSql, err := t.translateMapEquals(operand, key, value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("not (%s)", existsSql), nil
}

func (t *FilterTranslator) resolveEnumName(enumDesc protoreflect.EnumDescriptor, value int64) (string, bool) {
	if value < math.MinInt32 || value > math.MaxInt32 {
		return "", false
	}
	enumValue := enumDesc.Values().ByNumber(protoreflect.EnumNumber(value))
	if enumValue == nil {
		return "", false
	}
	return string(enumValue.Name()), true
}

func (t *FilterTranslator) translateEnumEquals(leftTr, rightTr filterTranslatorResult) (result filterTranslatorResult, err error) {
	enumDesc, intVal, fieldSql, ok := t.extractEnumComparison(leftTr, rightTr)
	if !ok {
		err = t.checkUnsupportedEnumComparison(leftTr, rightTr)
		return
	}
	name, found := t.resolveEnumName(enumDesc, intVal)
	if !found {
		err = fmt.Errorf("unknown enum value %d for %s", intVal, enumDesc.FullName())
		return
	}
	text, escaped := t.translateString(name, "")
	if escaped {
		result.sql = fmt.Sprintf("%s = e'%s'", fieldSql, text)
	} else {
		result.sql = fmt.Sprintf("%s = '%s'", fieldSql, text)
	}
	result.precedence = filterTranslatorComparisonPrecedence
	result.kind = filterTranslatorBooleanKind
	return
}

func (t *FilterTranslator) translateEnumNotEquals(leftTr, rightTr filterTranslatorResult) (result filterTranslatorResult, err error) {
	enumDesc, intVal, fieldSql, ok := t.extractEnumComparison(leftTr, rightTr)
	if !ok {
		err = t.checkUnsupportedEnumComparison(leftTr, rightTr)
		return
	}
	name, found := t.resolveEnumName(enumDesc, intVal)
	if !found {
		err = fmt.Errorf("unknown enum value %d for %s", intVal, enumDesc.FullName())
		return
	}
	text, escaped := t.translateString(name, "")
	if escaped {
		result.sql = fmt.Sprintf("%s != e'%s'", fieldSql, text)
	} else {
		result.sql = fmt.Sprintf("%s != '%s'", fieldSql, text)
	}
	result.precedence = filterTranslatorComparisonPrecedence
	result.kind = filterTranslatorBooleanKind
	return
}

func (t *FilterTranslator) checkUnsupportedEnumComparison(leftTr, rightTr filterTranslatorResult) error {
	if leftTr.enumDesc != nil && rightTr.kind == filterTranslatorNumericKind {
		return fmt.Errorf(
			"comparison of enum '%s' requires a literal integer value",
			leftTr.enumDesc.FullName(),
		)
	}
	if rightTr.enumDesc != nil && leftTr.kind == filterTranslatorNumericKind {
		return fmt.Errorf(
			"comparison of enum '%s' requires a literal integer value",
			rightTr.enumDesc.FullName(),
		)
	}
	return nil
}

func (t *FilterTranslator) extractEnumComparison(leftTr, rightTr filterTranslatorResult) (
	enumDesc protoreflect.EnumDescriptor, intVal int64, fieldSql string, ok bool,
) {
	if leftTr.enumDesc != nil && rightTr.hasIntValue {
		return leftTr.enumDesc, rightTr.intValue, leftTr.sql, true
	}
	if rightTr.enumDesc != nil && leftTr.hasIntValue {
		return rightTr.enumDesc, leftTr.intValue, rightTr.sql, true
	}
	return nil, 0, "", false
}

func (t *filterTranslation) translateInList(key ast.Expr, list ast.ListExpr) (result filterTranslatorResult, err error) {
	values := list.Elements()
	if len(values) == 0 {
		result.sql = "false"
		result.kind = filterTranslatorBooleanKind
		result.precedence = filterTranslatorMaxPrecedence
		return
	}
	keyTr, err := t.translate(key)
	if err != nil {
		return
	}
	valueTrs := make([]filterTranslatorResult, len(values))
	for i, value := range values {
		if value.Kind() != ast.LiteralKind {
			err = fmt.Errorf("value %d isn't a literal", i)
			return
		}
		valueTrs[i], err = t.translate(value)
		if err != nil {
			return
		}
	}
	if keyTr.enumDesc != nil {
		for i, valueTr := range valueTrs {
			if !valueTr.hasIntValue {
				err = fmt.Errorf(
					"comparison of enum '%s' requires a literal integer value",
					keyTr.enumDesc.FullName(),
				)
				return
			}
			name, found := t.resolveEnumName(keyTr.enumDesc, valueTr.intValue)
			if !found {
				err = fmt.Errorf("unknown enum value %d for %s", valueTr.intValue, keyTr.enumDesc.FullName())
				return
			}
			text, escaped := t.translateString(name, "")
			if escaped {
				valueTrs[i].sql = fmt.Sprintf("e'%s'", text)
			} else {
				valueTrs[i].sql = fmt.Sprintf("'%s'", text)
			}
		}
	}
	var buffer bytes.Buffer
	if keyTr.precedence < filterTranslatorInPrecedence {
		fmt.Fprintf(&buffer, "(%s)", keyTr.sql)
	} else {
		buffer.WriteString(keyTr.sql)
	}
	buffer.WriteString(" in (")
	for i, valueTr := range valueTrs {
		if i > 0 {
			buffer.WriteString(", ")
		}
		buffer.WriteString(valueTr.sql)
	}
	buffer.WriteString(")")
	result.sql = buffer.String()
	result.kind = filterTranslatorBooleanKind
	result.precedence = filterTranslatorInPrecedence
	return
}

func (t *filterTranslation) translateInField(key ast.Expr, value ast.SelectExpr) (result filterTranslatorResult, err error) {
	keyTr, err := t.translate(key)
	if err != nil {
		return
	}
	valueTr, err := t.translateSelectField(value)
	if err != nil {
		return
	}
	var buffer bytes.Buffer
	switch valueTr.kind {
	case filterTranslatorMapKind:
		mapOperand := valueTr.sql
		// Keep literal membership checks on the indexed column when their key has
		// already passed the public reserved-key validation. Dynamic keys must
		// query the projected map, or a value from an ordinary key could be used
		// to probe for the presence of a reserved key.
		if valueTr.mapRawOperand != "" && (!t.isPublic || keyTr.hasStringValue) {
			mapOperand = valueTr.mapRawOperand
		}
		buffer.WriteString(mapOperand)
		buffer.WriteString(" ? ")
		if !keyTr.hasStringValue {
			buffer.WriteByte('(')
		}
		buffer.WriteString(keyTr.sql)
		if !keyTr.hasStringValue {
			buffer.WriteByte(')')
		}
		result.precedence = filterTranslatorOtherPrecedence
	case filterTranslatorJsonArrayKind:
		// Repeated enums are stored as names, while CEL uses integer values.
		if valueTr.enumDesc != nil {
			if !keyTr.hasIntValue {
				err = fmt.Errorf("membership of enum '%s' requires a literal integer value", valueTr.enumDesc.FullName())
				return
			}
			if keyTr.intValue == 0 {
				err = fmt.Errorf("membership of enum '%s' does not support zero values stored as null", valueTr.enumDesc.FullName())
				return
			}
			name, found := t.resolveEnumName(valueTr.enumDesc, keyTr.intValue)
			if !found {
				err = fmt.Errorf("unknown enum value %d for %s", keyTr.intValue, valueTr.enumDesc.FullName())
				return
			}
			t.args = append(t.args, name)
			keyTr.sql = fmt.Sprintf("$%d::text", t.baseArgs+len(t.args))
		}
		buffer.WriteString(valueTr.sql)
		buffer.WriteString(" @> jsonb_build_array(")
		buffer.WriteString(keyTr.sql)
		buffer.WriteString(")")
		result.precedence = filterTranslatorOtherPrecedence
	default:
		err = fmt.Errorf("'in' operator isn't supported for field of kind '%s'", valueTr.kind)
		return
	}
	result.sql = buffer.String()
	result.kind = filterTranslatorBooleanKind
	return
}

func (t *filterTranslation) translateToLike(funcName string, target ast.Expr, pattern ast.Expr,
	patternPrefix, patternSuffix string) (result filterTranslatorResult,
	err error) {
	var buffer bytes.Buffer
	targetTr, err := t.translate(target)
	if err != nil {
		return
	}
	targetTr, err = t.castToString(targetTr)
	if err != nil {
		return
	}
	if targetTr.precedence < filterTranslatorInPrecedence {
		buffer.WriteString("(")
		buffer.WriteString(targetTr.sql)
		buffer.WriteString(")")
	} else {
		buffer.WriteString(targetTr.sql)
	}
	buffer.WriteString(" like ")
	if pattern.Kind() != ast.LiteralKind {
		err = fmt.Errorf("argument of the '%s' function must be a string literal", funcName)
		return
	}
	patternLiteral := pattern.AsLiteral()
	patternValue, ok := patternLiteral.Value().(string)
	if !ok {
		err = fmt.Errorf("argument of the '%s' function must be a string literal", funcName)
		return
	}
	patternText, patternEscaped := t.translateString(patternValue, "%_")
	if patternEscaped {
		buffer.WriteString("e")
	}
	buffer.WriteString("'")
	buffer.WriteString(patternPrefix)
	buffer.WriteString(patternText)
	buffer.WriteString(patternSuffix)
	buffer.WriteString("'")
	result.sql = buffer.String()
	result.kind = filterTranslatorBooleanKind
	result.precedence = filterTranslatorInPrecedence
	return
}

func (t *filterTranslation) translateSelectField(expr ast.SelectExpr) (result filterTranslatorResult, err error) {
	operandTr, err := t.translate(expr.Operand())
	if err != nil {
		return
	}
	fieldName := expr.FieldName()
	testOnly := expr.IsTestOnly()
	switch operandTr.kind {
	case filterTranslatorThisKind:
		result, err = t.translateSelectThisField(fieldName, testOnly)
	case filterTranslatorMdKind:
		result, err = t.translateSelectThisMdField(fieldName, testOnly)
	case filterTranslatorJsonKind:
		result, err = t.translateSelectJsonField(operandTr.sql, operandTr.desc, fieldName, testOnly)
		if err == nil && testOnly {
			result.sql = "coalesce(" + result.sql + ", false)"
		}
	default:
		err = fmt.Errorf("select of field '%s' of kind '%s' isn't supported", fieldName, operandTr.kind)
		return
	}
	result.precedence = filterTranslatorMaxPrecedence
	return
}

func (t *FilterTranslator) translateSelectThisField(fieldName string, testOnly bool) (result filterTranslatorResult,
	err error) {
	switch fieldName {
	case "id":
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			result.kind = filterTranslatorStringKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "metadata":
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = ""
			result.kind = filterTranslatorMdKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	default:
		result, err = t.translateSelectJsonField("data", t.thisDesc, fieldName, testOnly)
	}
	return
}

func (t *FilterTranslator) translateSelectThisMdField(fieldName string,
	testOnly bool) (result filterTranslatorResult, err error) {
	switch fieldName {
	case "name":
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			if t.isProject {
				result.kind = filterTranslatorLtreeKind
			} else {
				result.kind = filterTranslatorStringKind
			}
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "project":
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			result.kind = filterTranslatorLtreeKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "creation_timestamp":
		// Note that we don't need to worry about this being null, because it will never be.
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			result.kind = filterTranslatorTimeKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "deletion_timestamp":
		// The deletion timestamp doesn't accept null values in the database, instead it is set to the Unix
		// epoch when there object hasn't been deleted, so we need to translate that into a null in order to be
		// able to compare to other things that may be null. For example the following filter expression:
		//
		//	this.metadata.deletion_timestamp != null
		//
		// Can't be translated into this, because the result will always be `true``:
		//
		//	deletion_timestamp is not null
		//
		// Instead we will translate into this:
		//
		//	nullif(deletion_timestamp, '1970-01-01 00:00:00Z') is not null
		//
		// That will return `false` if the date is set to the Unix epoch, and `true` if the date has any other
		// value.
		if testOnly {
			result.sql = fmt.Sprintf("%s != '1970-01-01 00:00:00Z'", fieldName)
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fmt.Sprintf("nullif(%s, '1970-01-01 00:00:00Z')", fieldName)
			result.kind = filterTranslatorTimeKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "creator", "tenant":
		if testOnly {
			result.sql = fmt.Sprintf("%s != ''", fieldName)
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			result.kind = filterTranslatorStringKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	case "labels", "annotations":
		if testOnly {
			result.sql = "true"
			result.kind = filterTranslatorBooleanKind
			result.precedence = filterTranslatorMaxPrecedence
		} else {
			result.sql = fieldName
			result.mapRawOperand = fieldName
			if t.isPublic {
				operand := publicMetadataLabelsOperand
				if fieldName == "annotations" {
					operand = publicMetadataAnnotationsOperand
				}
				result.sql, err = publicMetadataMapSQL(operand)
				if err != nil {
					return
				}
			}
			result.kind = filterTranslatorMapKind
			result.precedence = filterTranslatorMaxPrecedence
		}
	default:
		err = fmt.Errorf("metadata doesn't have a '%s' field", fieldName)
	}
	return
}

type publicMetadataMapOperand uint8

const (
	publicMetadataLabelsOperand publicMetadataMapOperand = iota
	publicMetadataAnnotationsOperand
)

func publicMetadataMapSQL(operand publicMetadataMapOperand) (string, error) {
	var operandSQL string
	switch operand {
	case publicMetadataLabelsOperand:
		operandSQL = "labels"
	case publicMetadataAnnotationsOperand:
		operandSQL = "annotations"
	default:
		return "", fmt.Errorf("unsupported public metadata map operand %d", operand)
	}

	return fmt.Sprintf(
		`coalesce((select jsonb_object_agg(public_metadata.key, public_metadata.value) `+
			`from jsonb_each(%s) as public_metadata(key, value) `+
			`where position('/' in public_metadata.key) = 0 or `+
			`(split_part(public_metadata.key, '/', 1) <> '%s' and `+
			`split_part(public_metadata.key, '/', 1) not like '%%.%s')), '{}'::jsonb)`,
		operandSQL, metadatautil.ReservedMetadataDomain, metadatautil.ReservedMetadataDomain,
	), nil
}

func (t *FilterTranslator) translateSelectJsonField(operandSql string, msgDesc protoreflect.MessageDescriptor,
	fieldName string, testOnly bool) (result filterTranslatorResult, err error) {
	if fieldName == "volumes" && msgDesc.FullName() == "osac.public.v1.ComputeInstanceStatus" {
		return publicComputeInstanceVolumes(operandSql, msgDesc.Fields().ByName("volumes"), testOnly), nil
	}
	// Escape the field name the same way translateIndex escapes map keys, instead of interpolating it into the
	// SQL text directly: fieldName always originates from a CEL field selector, so in practice it is already
	// restricted to safe identifier characters, but this keeps the JSON key construction here from depending on
	// that external guarantee.
	fieldText, fieldEscaped := t.translateString(fieldName, "")
	var fieldSql string
	if fieldEscaped {
		fieldSql = "e'" + fieldText + "'"
	} else {
		fieldSql = "'" + fieldText + "'"
	}
	if testOnly {
		result.sql = fmt.Sprintf("%s ? %s", operandSql, fieldSql)
		result.kind = filterTranslatorBooleanKind
		result.precedence = filterTranslatorOtherPrecedence
		return
	}
	fieldDesc := msgDesc.Fields().ByName(protoreflect.Name(fieldName))
	if fieldDesc == nil {
		err = fmt.Errorf("type '%s' doesn't have a '%s' field", msgDesc.FullName(), fieldName)
		return
	}
	// Map fields are stored as JSONB objects — use -> to preserve the object structure, so that bracket-index
	// and 'in' translate against it instead of falling into the generic message-kind case below:
	if fieldDesc.IsMap() {
		result.sql = fmt.Sprintf("%s->%s", operandSql, fieldSql)
		result.kind = filterTranslatorMapKind
		result.precedence = filterTranslatorMaxPrecedence
		return
	}
	// Repeated fields are stored as JSONB arrays — use -> to preserve the array structure:
	if fieldDesc.IsList() {
		result.sql = fmt.Sprintf("%s->%s", operandSql, fieldSql)
		result.kind = filterTranslatorJsonArrayKind
		result.desc = fieldDesc.Message()
		if fieldDesc.Kind() == protoreflect.EnumKind {
			result.enumDesc = fieldDesc.Enum()
		}
		result.precedence = filterTranslatorMaxPrecedence
		return
	}
	fieldKind := fieldDesc.Kind()
	switch fieldKind {
	case protoreflect.BoolKind:
		result.sql = fmt.Sprintf("coalesce(cast(%s->>%s as bool), false)", operandSql, fieldSql)
		result.kind = filterTranslatorBooleanKind
	case protoreflect.Int32Kind:
		result.sql = fmt.Sprintf("cast(%s->>%s as integer)", operandSql, fieldSql)
		result.kind = filterTranslatorNumericKind
	case protoreflect.Int64Kind:
		result.sql = fmt.Sprintf("cast(%s->>%s as bigint)", operandSql, fieldSql)
		result.kind = filterTranslatorNumericKind
	case protoreflect.FloatKind:
		result.sql = fmt.Sprintf("cast(%s->>%s as real)", operandSql, fieldSql)
		result.kind = filterTranslatorNumericKind
	case protoreflect.DoubleKind:
		result.sql = fmt.Sprintf("cast(%s->>%s as double precision)", operandSql, fieldSql)
		result.kind = filterTranslatorNumericKind
	case protoreflect.StringKind:
		result.sql = fmt.Sprintf("%s->>%s", operandSql, fieldSql)
		result.kind = filterTranslatorStringKind
	case protoreflect.EnumKind:
		result.sql = fmt.Sprintf("%s->>%s", operandSql, fieldSql)
		result.kind = filterTranslatorStringKind
		result.enumDesc = fieldDesc.Enum()
	case protoreflect.MessageKind:
		msgDesc := fieldDesc.Message()
		switch msgDesc {
		case t.tsDesc:
			result.sql = fmt.Sprintf("cast(%s->>%s as timestamp with time zone)", operandSql, fieldSql)
			result.kind = filterTranslatorTimeKind
		default:
			result.sql = fmt.Sprintf("%s->%s", operandSql, fieldSql)
			result.kind = filterTranslatorJsonKind
			result.desc = fieldDesc.Message()
		}
	default:
		err = fmt.Errorf(
			"select of JSON field '%s' of type '%s' of kind '%s' isn't supported",
			fieldName, msgDesc.FullName(), fieldKind,
		)
		return
	}
	result.precedence = filterTranslatorMaxPrecedence
	return
}

// Public ComputeInstance filters see the same registered volumes as public responses.
func publicComputeInstanceVolumes(operandSQL string, field protoreflect.FieldDescriptor, testOnly bool) filterTranslatorResult {
	registered := fmt.Sprintf(`jsonb_path_query_array(%s->'volumes', '$[*] ? (exists(@.volume_id) && @.volume_id != "")')`, operandSQL)
	// An empty list is absent for has(), but remains a list in value expressions.
	if testOnly {
		return filterTranslatorResult{
			sql:        "nullif(" + registered + ", '[]'::jsonb) is not null",
			kind:       filterTranslatorBooleanKind,
			precedence: filterTranslatorOtherPrecedence,
		}
	}
	return filterTranslatorResult{
		sql:        "coalesce(" + registered + ", '[]'::jsonb)",
		kind:       filterTranslatorJsonArrayKind,
		desc:       field.Message(),
		precedence: filterTranslatorMaxPrecedence,
	}
}

func (t *FilterTranslator) castToString(input filterTranslatorResult) (result filterTranslatorResult, err error) {
	switch input.kind {
	case filterTranslatorStringKind:
		result = input
	default:
		result.sql = fmt.Sprintf("cast(%s as text)", input.sql)
		result.kind = filterTranslatorStringKind
		result.precedence = filterTranslatorMaxPrecedence
	}
	return
}
