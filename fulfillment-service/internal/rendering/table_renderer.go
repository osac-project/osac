/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package rendering

import (
	"context"
	"embed"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/pb"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/common/types/traits"
	"github.com/google/cel-go/ext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/dynamicpb"
	"gopkg.in/yaml.v3"

	"github.com/osac-project/osac/fulfillment-service/internal/config"
	"github.com/osac-project/osac/fulfillment-service/internal/reflection"
	"github.com/osac-project/osac/fulfillment-service/internal/util"
)

//go:embed tables
var tablesFS embed.FS

// tableLayout describes how to render protocol buffers messages in tabular form.
type tableLayout struct {
	// Columns describes how fields of the message are mapped to columns.
	Columns []*columnLayout `yaml:"columns,omitempty"`
}

// columnLayout describes how to render a field of a protocol buffers message as a column in a table.
type columnLayout struct {
	// Header is the text of the header for the colum. The default is to use the name of the field in upper case
	// and replacing underscores with spaces.
	Header string `yaml:"header,omitempty"`

	// Value is a CEL expression that will be used to calculate the rendered value. The expression can access
	// the message via the `this` built-in variable.
	Value string `yaml:"value,omitempty"`

	// When is an optional CEL expression that decides whether the column is rendered. The column is omitted
	// when no object satisfies the expression, which lets a table hide a column that none of its objects
	// populate.
	When string `yaml:"when,omitempty"`

	// Type is the name of the type of the result of the expression. This is only needed when the result of the
	// expression is an enum value or an identifier that needs to be translated into a type.
	//
	// When the result is a enum value, then the 'type' field should contain the name of the enum type, and it
	// will be used to translate the integer value into the name of the enum value shortened to eliminate the
	// prefix common to all the enum values of that type.
	//
	// When the result is an identifier the 'type' field should be the name of the type, and it will be used to
	// find the name of the object.
	Type protoreflect.FullName `yaml:"type,omitempty"`
}

// TableRendererBuilder is used to create table renderers. Don't create instances of this type directly, use the
// NewTableRenderer function instead.
type TableRendererBuilder struct {
	logger *slog.Logger
	helper reflection.Helper
	writer io.Writer
}

// TableRenderer is responsible for rendering protocol buffer messages as tables. Don't create instances of this type
// directly, use the NewTableRenderer function instead.
type TableRenderer struct {
	logger *slog.Logger
	helper reflection.Helper
	writer *tabwriter.Writer
	cache  map[protoreflect.FullName]map[string]proto.Message
}

// NewTableRenderer creates a new builder for table renderers.
func NewTableRenderer() *TableRendererBuilder {
	return &TableRendererBuilder{}
}

// SetLogger sets the logger that the renderer will use to write messages to the log. This is mandatory.
func (b *TableRendererBuilder) SetLogger(value *slog.Logger) *TableRendererBuilder {
	b.logger = value
	return b
}

// SetHelper sets the reflection helper that will be used to introspect objects. This is mandatory.
func (b *TableRendererBuilder) SetHelper(value reflection.Helper) *TableRendererBuilder {
	b.helper = util.NormalizeNil(value)
	return b
}

// SetWriter sets the writer that the renderer will use to write messages to the console. This is mandatory.
func (b *TableRendererBuilder) SetWriter(value io.Writer) *TableRendererBuilder {
	b.writer = value
	return b
}

// Build uses the data stored in the builder to create a new table renderer.
func (b *TableRendererBuilder) Build() (result *TableRenderer, err error) {
	// Check parameters:
	if b.logger == nil {
		err = fmt.Errorf("logger is mandatory")
		return
	}
	if b.helper == nil {
		err = fmt.Errorf("helper is mandatory")
		return
	}
	if b.writer == nil {
		err = fmt.Errorf("writer is mandatory")
		return
	}

	// Create a tab writer for proper column alignment of output:
	writer := tabwriter.NewWriter(b.writer, 0, 0, 2, ' ', 0)

	// Create the cache:
	cache := map[protoreflect.FullName]map[string]proto.Message{}

	// Create and populate the object:
	result = &TableRenderer{
		logger: b.logger,
		helper: b.helper,
		writer: writer,
		cache:  cache,
	}
	return
}

// Render renders the given objects as a table to stdout. The objects parameter must be a slice of objects that
// implement the proto.Message interface.
func (r *TableRenderer) Render(ctx context.Context, objects any) error {
	// Check that the objects parameter is a slice of objects that implement the proto.Message interface:
	list := reflect.ValueOf(objects)
	if list.Kind() != reflect.Slice {
		return fmt.Errorf(
			"objects parameter must be a slice of protobuf messages, but it is of type %T",
			objects,
		)
	}
	if list.Len() == 0 {
		return nil
	}

	// Convert the list to a slice of protobuf messages:
	messages := make([]proto.Message, list.Len())
	for i := range list.Len() {
		messages[i] = list.Index(i).Interface().(proto.Message)
	}

	// Get the object helper from the first object:
	descriptor := messages[0].ProtoReflect().Descriptor()
	helper := r.helper.Lookup(string(descriptor.FullName()))
	if helper == nil {
		return fmt.Errorf("failed to find object helper for type %q", descriptor.FullName())
	}

	// Try to load the table definition for this object type.
	// If loading fails for any reason (file not found, parse error, etc.),
	// fall back to the default table so the CLI remains functional.
	table, err := r.loadTable(helper)
	if err != nil {
		r.logger.Warn(
			"Failed to load table definition, using default",
			slog.String("type", string(helper.FullName())),
			slog.Any("error", err),
		)
		table = r.defaultTable()
	} else if table == nil {
		table = r.defaultTable()
	}

	// When no tenant is selected, inject a TENANT column for tenant-scoped types so users can
	// see which tenant each resource belongs to.
	if config.TenantFromContext(ctx) == "" && helper.IsTenantScoped() {
		hasTenantCol := slices.ContainsFunc(table.Columns, func(c *columnLayout) bool {
			return c.Header == "TENANT"
		})
		if !hasTenantCol {
			tenantCol := &columnLayout{
				Header: "TENANT",
				Value:  "has(this.metadata.tenant)? this.metadata.tenant: '-'",
			}
			table.Columns = slices.Insert(table.Columns, 0, tenantCol)
		}
	}

	// Always show a DELETING column so users can see objects being torn down.
	// TODO: remove this column once all resource types have DELETING in their state enum.
	deletingCol := &columnLayout{
		Header: "DELETING",
		Value:  "has(this.metadata.deletion_timestamp)? 'Yes': '-'",
	}
	table.Columns = slices.Insert(table.Columns, 1, deletingCol)

	// Get the descriptor for the object type:
	thisDesc := helper.Descriptor()

	// Build CEL environment. Only the row type is registered eagerly; lookup targets are
	// registered lazily inside lookupFunction when the expression actually evaluates lookup().
	celEnv, err := cel.NewEnv(
		cel.Types(dynamicpb.NewMessage(thisDesc)),
		cel.Variable("this", cel.ObjectType(string(thisDesc.FullName()))),
		ext.Strings(),
		r.lookupFunction(ctx),
	)
	if err != nil {
		return fmt.Errorf("failed to create CEL environment: %w", err)
	}

	// Compile the CEL expressions for the columns:
	prgs := make([]cel.Program, len(table.Columns))
	for i, col := range table.Columns {
		ast, issues := celEnv.Compile(col.Value)
		err = issues.Err()
		if err != nil {
			return fmt.Errorf(
				"failed to compile CEL expression %q for column %q of type %q: %w",
				col.Value, col.Header, helper, err,
			)
		}
		prg, err := celEnv.Program(ast)
		if err != nil {
			return fmt.Errorf(
				"failed to create CEL program from expression %q for column %q of type %q: %w",
				col.Value, col.Header, helper, err,
			)
		}
		prgs[i] = prg
	}

	// Drop the optional columns that none of the objects ask to show. This lets a table hide, for example,
	// an optional field that the server omits from every listed object.
	columns := make([]*columnLayout, 0, len(table.Columns))
	programs := make([]cel.Program, 0, len(prgs))
	for i, col := range table.Columns {
		if col.When != "" {
			visible, err := r.visible(celEnv, col.When, messages)
			if err != nil {
				return fmt.Errorf(
					"failed to evaluate condition %q for column %q of type %q: %w",
					col.When, col.Header, helper, err,
				)
			}
			if !visible {
				continue
			}
		}
		columns = append(columns, col)
		programs = append(programs, prgs[i])
	}

	// Render the table and remember to flush the writer when done:
	defer r.writer.Flush()
	err = r.renderHeader(columns)
	if err != nil {
		return err
	}
	for _, message := range messages {
		err := r.renderRow(ctx, columns, programs, message, helper)
		if err != nil {
			return err
		}
	}

	return nil
}

// visible reports whether the given condition is satisfied by at least one of the objects.
func (r *TableRenderer) visible(env *cel.Env, expression string, messages []proto.Message) (bool, error) {
	ast, issues := env.Compile(expression)
	if err := issues.Err(); err != nil {
		return false, err
	}
	program, err := env.Program(ast)
	if err != nil {
		return false, err
	}
	for _, message := range messages {
		vars, err := cel.PartialVars(map[string]any{"this": message})
		if err != nil {
			return false, err
		}
		result, _, err := program.Eval(vars)
		if err != nil {
			return false, err
		}
		if result == types.True {
			return true, nil
		}
	}
	return false, nil
}

// loadTable loads the table definition for the given object type from the embedded filesystem.
func (r *TableRenderer) loadTable(helper reflection.ObjectHelper) (result *tableLayout, err error) {
	// Try to read the table definition file:
	file := fmt.Sprintf("%s.yaml", helper.FullName())
	data, err := fs.ReadFile(tablesFS, path.Join("tables", file))
	if err != nil {
		// If the file doesn't exist, that's okay - we'll use the default table.
		// This handles both fs.ErrNotExist and any path-related errors.
		r.logger.Debug(
			"Table definition not found, will use default",
			slog.String("type", string(helper.FullName())),
			slog.String("file", file),
		)
		return nil, nil
	}

	// Unmarshal the table definition:
	var table tableLayout
	err = yaml.Unmarshal(data, &table)
	if err != nil {
		err = fmt.Errorf(
			"failed to unmarshal table definition file %q: %w",
			file, err,
		)
		return
	}
	result = &table
	return
}

// defaultTable returns a default table definition with ID and NAME columns.
func (r *TableRenderer) defaultTable() *tableLayout {
	return &tableLayout{
		Columns: []*columnLayout{
			{
				Header: "ID",
				Value:  "this.id",
			},
			{
				Header: "NAME",
				Value:  "has(this.metadata.name)? this.metadata.name: '-'",
			},
		},
	}
}

// renderHeader renders the table header with column names.
func (r *TableRenderer) renderHeader(cols []*columnLayout) error {
	for i, col := range cols {
		if i > 0 {
			fmt.Fprint(r.writer, "\t")
		}
		fmt.Fprintf(r.writer, "%s", col.Header)
	}
	fmt.Fprintf(r.writer, "\n")
	return nil
}

// renderRow renders a single row of the table.
func (r *TableRenderer) renderRow(ctx context.Context, cols []*columnLayout, prgs []cel.Program, object proto.Message,
	helper reflection.ObjectHelper) error {
	// Wrap the object in a top-level "this" field to avoid conflicts with reserved words:
	in := map[string]any{
		"this": object,
	}
	celVars, err := cel.PartialVars(in)
	if err != nil {
		return fmt.Errorf(
			"failed to set variables for CEL expression for type %q: %w",
			helper, err,
		)
	}

	// Render each column:
	for i := range len(cols) {
		if i > 0 {
			fmt.Fprintf(r.writer, "\t")
		}
		col := cols[i]
		prg := prgs[i]

		// Evaluate the CEL expression:
		var out ref.Val
		out, _, err = prg.Eval(celVars)
		if err != nil {
			return fmt.Errorf(
				"failed to evaluate CEL expression %q for column %q of type %q: %w",
				col.Value, col.Header, helper, err,
			)
		}

		// Render the cell value:
		err = r.renderCell(ctx, col, out)
		if err != nil {
			return fmt.Errorf(
				"failed to render value %q for column %q of type %q: %w",
				out, col.Header, helper, err,
			)
		}
	}
	fmt.Fprintf(r.writer, "\n")
	return nil
}

// renderCell renders a single cell in the table.
func (r *TableRenderer) renderCell(ctx context.Context, col *columnLayout, val ref.Val) error {
	switch val := val.(type) {
	case types.Int:
		if col.Type != "" {
			enumType, _ := protoregistry.GlobalTypes.FindEnumByName(col.Type)
			if enumType != nil {
				return r.renderCellEnum(val, enumType.Descriptor())
			}
			r.logger.Error(
				"Failed to find enum type",
				slog.String("type", string(col.Type)),
			)
		}
	case types.String:
		if col.Type != "" {
			messageType, _ := protoregistry.GlobalTypes.FindMessageByName(col.Type)
			if messageType != nil {
				return r.renderCellLookup(ctx, val, messageType.Descriptor())
			}
		}
	case traits.Lister:
		if col.Type != "" {
			enumType, err := protoregistry.GlobalTypes.FindEnumByName(col.Type)
			if err != nil {
				r.logger.Error(
					"Failed to find enum type for list column",
					slog.String("type", string(col.Type)),
					slog.Any("error", err),
				)
			} else if enumType != nil {
				return r.renderCellEnumList(val, enumType.Descriptor())
			}
		}
	}
	return r.renderCellAny(val)
}

// formatEnumValue converts a numeric enum value to its shortened human-readable name.
// It strips the common prefix shared by all values of the enum type (e.g. "ARCHITECTURE_AMD64"
// becomes "AMD64").
func formatEnumValue(num int64, enumDesc protoreflect.EnumDescriptor) string {
	valueDescs := enumDesc.Values()
	valueDesc := valueDescs.ByNumber(protoreflect.EnumNumber(num)) // #nosec G115 -- proto enum fits int32
	if valueDesc == nil {
		return fmt.Sprintf("UNKNOWN:%d", num)
	}
	valueTxt := string(valueDesc.Name())

	// If the enum has been created according to our style guide then all the values should have a prefix with the
	// name of the type, for example `CLUSTER_STATE_PENDING`. That prefix is not useful for humans, so we try
	// to remove it. To do so we find the value with number zero, which should end with `_UNSPECIFIED`, extract the
	// prefix from that and remove it from the representation of the value.
	unspecifiedDesc := valueDescs.ByNumber(protoreflect.EnumNumber(0))
	unspecifiedText := string(unspecifiedDesc.Name())
	prefixIndex := strings.LastIndex(unspecifiedText, "_")
	if prefixIndex != -1 {
		prefixTxt := unspecifiedText[0:prefixIndex]
		if strings.HasPrefix(valueTxt, prefixTxt) {
			valueTxt = valueTxt[prefixIndex+1:]
		}
	}

	return valueTxt
}

// renderCellEnum renders an enum value as a string.
func (r *TableRenderer) renderCellEnum(val types.Int, enumDesc protoreflect.EnumDescriptor) error {
	_, err := fmt.Fprintf(r.writer, "%s", formatEnumValue(int64(val), enumDesc))
	return err
}

// renderCellEnumList renders a repeated enum field as a comma-separated list of shortened names.
func (r *TableRenderer) renderCellEnumList(list traits.Lister, enumDesc protoreflect.EnumDescriptor) error {
	size := list.Size().(types.Int)
	if size == 0 {
		_, err := fmt.Fprintf(r.writer, "-")
		return err
	}
	var parts []string
	for i := types.Int(0); i < size; i++ {
		elem := list.Get(i)
		intVal, ok := elem.(types.Int)
		if !ok {
			parts = append(parts, fmt.Sprintf("%v", elem))
			continue
		}
		parts = append(parts, formatEnumValue(int64(intVal), enumDesc))
	}
	_, err := fmt.Fprintf(r.writer, "%s", strings.Join(parts, ","))
	return err
}

// renderCellLookup renders a lookup value (identifier to name translation).
func (r *TableRenderer) renderCellLookup(ctx context.Context, val types.String,
	messageDesc protoreflect.MessageDescriptor) error {
	key := string(val)
	var text string
	if key != "" {
		text = r.lookupName(ctx, messageDesc.FullName(), key)
	} else {
		text = "-"
	}
	_, err := fmt.Fprintf(r.writer, "%s", text)
	return err
}

// lookupName looks up a name from an identifier.
func (r *TableRenderer) lookupName(ctx context.Context, messageFullName protoreflect.FullName,
	key string) string {
	object := r.resolveObject(ctx, messageFullName, key)
	if object == nil {
		return key
	}
	helper := r.helper.Lookup(string(messageFullName))
	if helper == nil {
		return key
	}
	name := helper.GetName(object)
	if name == "" {
		return key
	}
	return name
}

// resolveObject fetches and caches an object by id or name.
func (r *TableRenderer) resolveObject(ctx context.Context, targetType protoreflect.FullName,
	key string) proto.Message {
	// Check if the result is already in the cache and return it immediately if so, otherwise
	// remember to update the cache when done:
	cache, ok := r.cache[targetType]
	if !ok {
		cache = map[string]proto.Message{}
		r.cache[targetType] = cache
	}
	if object, ok := cache[key]; ok {
		return object
	}

	// Find the object helper:
	helper := r.helper.Lookup(string(targetType))
	if helper == nil {
		r.logger.ErrorContext(
			ctx,
			"Failed to find object helper for type",
			slog.String("type", string(targetType)),
		)
		cache[key] = nil
		return nil
	}

	// Find the objects whose identifier or name matches the key:
	filter := fmt.Sprintf(
		"this.id == %[1]q || this.metadata.name == %[1]q",
		key,
	)
	lookupCtx := config.TenantIntoContext(ctx, "")
	listResult, err := helper.List(lookupCtx, reflection.ListOptions{
		Filter: filter,
	})
	if err != nil {
		r.logger.ErrorContext(
			ctx,
			"Failed to list objects for lookup",
			slog.String("type", string(targetType)),
			slog.String("key", key),
			slog.Any("error", err),
		)
		cache[key] = nil
		return nil
	}

	// If there is no match return nil:
	if len(listResult.Items) == 0 {
		cache[key] = nil
		return nil
	}
	object := listResult.Items[0]
	cache[key] = object
	return object
}

// lookupFunction returns a CEL environment option that registers the lookup() function. The function
// takes a protobuf reference message (e.g. ClusterVersionReference) and returns the corresponding
// object (e.g. ClusterVersion) so that the CEL expression can navigate its fields.
//
// Each lookup target type gets its own CEL type registry, created lazily on first use and cached
// for the lifetime of the Render call. This avoids eagerly registering every resource type in the
// CEL environment.
func (r *TableRenderer) lookupFunction(ctx context.Context) cel.EnvOption {
	registries := map[protoreflect.FullName]*types.Registry{}

	return cel.Function("lookup",
		cel.Overload(
			"lookup_ref",
			[]*cel.Type{cel.DynType},
			cel.DynType,
			cel.UnaryBinding(func(val ref.Val) ref.Val {
				msg, ok := val.Value().(proto.Message)
				if !ok {
					return types.NewErr("lookup: expected a protobuf reference message, got %T", val.Value())
				}
				targetType, ok := referenceTargetType(msg.ProtoReflect().Descriptor())
				if !ok {
					r.logger.ErrorContext(
						ctx,
						"Failed to derive lookup target type from reference message",
						slog.String("message", string(msg.ProtoReflect().Descriptor().FullName())),
					)
					return types.NewErr(
						"lookup: cannot derive target type from %q",
						msg.ProtoReflect().Descriptor().FullName(),
					)
				}
				helper := r.helper.Lookup(string(targetType))
				if helper == nil {
					return types.NewErr("lookup: unknown target type %q", targetType)
				}

				registry, ok := registries[targetType]
				if !ok {
					var err error
					registry, err = types.NewRegistry()
					if err != nil {
						return types.NewErr(
							"lookup: failed to create type registry for %q: %v",
							targetType, err,
						)
					}
					for _, fd := range pb.CollectFileDescriptorSet(helper.Instance()) {
						if err = registry.RegisterDescriptor(fd); err != nil {
							return types.NewErr(
								"lookup: failed to register type %q: %v",
								targetType, err,
							)
						}
					}
					registries[targetType] = registry
				}

				key := referenceKey(msg)
				if key == "" {
					return registry.NativeToValue(helper.Instance())
				}
				object := r.resolveObject(ctx, targetType, key)
				if object == nil {
					return registry.NativeToValue(helper.Instance())
				}
				return registry.NativeToValue(object)
			}),
		),
	)
}

// referenceTargetType derives the full name of the type that a reference message points to, using
// the naming convention <Foo>Reference / <Foo>LocalReference -> <Foo>.
func referenceTargetType(msgDesc protoreflect.MessageDescriptor) (protoreflect.FullName, bool) {
	name := string(msgDesc.Name())
	for _, suffix := range []string{"LocalReference", "Reference"} {
		if base, ok := strings.CutSuffix(name, suffix); ok && base != "" {
			return msgDesc.FullName().Parent().Append(protoreflect.Name(base)), true
		}
	}
	return "", false
}

// referenceKey extracts the lookup key from a reference message, preferring id over name.
func referenceKey(msg proto.Message) string {
	if id, ok := reflection.ResolveFieldPath[string](msg, "id"); ok && id != "" {
		return id
	}
	if name, ok := reflection.ResolveFieldPath[string](msg, "name"); ok && name != "" {
		return name
	}
	return ""
}

// renderCellAny renders any value type as a string.
func (r *TableRenderer) renderCellAny(val ref.Val) error {
	_, err := fmt.Fprintf(r.writer, "%v", val)
	return err
}
