/*
Copyright (c) 2025 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package reflection

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	maps0 "maps"
	"sort"
	"strings"
	"sync"

	"github.com/gobuffalo/flect"
	"golang.org/x/exp/maps"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	// This is needed to ensure that the types and services are loaded into the protocol buffers registry, otherwise
	// they will be visible only if they are explicitly used in some part of the code.
	_ "github.com/osac-project/osac/proto/gen/osac/private/v1"
	_ "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Helper simplifies use of the protocol buffers reflection facility. It knows how to extract from the descriptors the
// list of message types that satisfy the conditions to be considered objects, as well as the services that support them
// and the methods to get, list, update and delete instances.
//
//go:generate mockgen -destination=reflection_helper_mock.go -package=reflection . Helper
type Helper interface {
	// Names returns the full names of the object types. The results are sorted by the order of the packages, and
	// alphabetically within each package.
	Names() []string

	// Singulars returns the object types in singular. The results are in lower case and sorted alphabetically.
	Singulars() []string

	// Plurals returns the object types in plural. The results are in lower case and sorted alphabetically.
	Plurals() []string

	// Lookup returns the helper for the given object type. Returns nil if there is no such object.
	Lookup(objectType string) ObjectHelper
}

// ObjectHelper contains information about a message type that satisfies the conditions to be considered an object.
//
//go:generate mockgen -destination=reflection_object_helper_mock.go -package=reflection . ObjectHelper
type ObjectHelper interface {
	Descriptor() protoreflect.MessageDescriptor
	Instance() proto.Message
	ServiceName() protoreflect.FullName
	FullName() protoreflect.FullName
	String() string
	Singular() string
	Plural() string
	List(ctx context.Context, options ListOptions) (ListResult, error)
	Get(ctx context.Context, id string) (proto.Message, error)
	GetId(object proto.Message) string
	GetName(object proto.Message) string
	GetMetadata(object proto.Message) Metadata
	Create(ctx context.Context, object proto.Message) (proto.Message, error)
	IsUpdatable() bool
	Update(ctx context.Context, object proto.Message) (UpdateResult, error)
	UpdateWithMask(ctx context.Context, original, edited proto.Message) (UpdateResult, error)
	Delete(ctx context.Context, id string) error
	FindObject(ctx context.Context, ref string, console Renderer) (proto.Message, error)
	SetTenant(object proto.Message, tenant string)
	GetTenant(object proto.Message) string
	IsTenantScoped() bool
	SetProject(object proto.Message, project string)
	GetProject(object proto.Message) string
	IsProjectScoped() bool
	UseGetForStructuredOutput() bool
}

// HelperBuilder contains the data and logic needed to create a reflection helper.
//
// Don't create instances of this type directly, use the NewHelper function instead.
type HelperBuilder struct {
	logger                      *slog.Logger
	connection                  grpc.ClientConnInterface
	lockedEdits                 bool
	packages                    map[string]int
	tenantFunc                  any
	projectFunc                 any
	getForStructuredOutputTypes map[protoreflect.Name]bool
}

// helper is the default implementation of the Helper interface.
type helper struct {
	logger                      *slog.Logger
	connection                  grpc.ClientConnInterface
	lockedEdits                 bool
	packages                    map[protoreflect.FullName]int
	scanOnce                    *sync.Once
	helpers                     []objectHelper
	tenantFunc                  func(context.Context) (string, error)
	projectFunc                 func(context.Context) (string, error)
	getForStructuredOutputTypes map[protoreflect.Name]bool
}

// NewHelper creates a builder that can then be used to configure a reflection helper.
func NewHelper() *HelperBuilder {
	return &HelperBuilder{}
}

// SetLogger sets the logger. This is mandatory.
func (b *HelperBuilder) SetLogger(value *slog.Logger) *HelperBuilder {
	b.logger = value
	return b
}

// SetLockedEdits sends sparse, version-locked updates for delegated edits.
func (b *HelperBuilder) SetLockedEdits(value bool) *HelperBuilder {
	b.lockedEdits = value
	return b
}

// SetConnection sets the gRPC connection that will be used to invoke methods. This is mandatory.
func (b *HelperBuilder) SetConnection(value grpc.ClientConnInterface) *HelperBuilder {
	b.connection = value
	return b
}

// AddPackage adds a protobuf package that will be scanned looking for types and services. The order parameter is
// used to specify the relative order of the package when presented to the user.
func (b *HelperBuilder) AddPackage(name string, order int) *HelperBuilder {
	if b.packages == nil {
		b.packages = make(map[string]int)
	}
	b.packages[name] = order
	return b
}

// AddPackages adds a map of protobuf packages that will be scanned looking for types and services. The key of the map
// is the name of the package and the value is the relative order of the package when presented to the user.
func (b *HelperBuilder) AddPackages(values map[string]int) *HelperBuilder {
	if b.packages == nil {
		b.packages = make(map[string]int)
	}
	maps0.Copy(b.packages, values)
	return b
}

// SetTenantFunc sets the function that returns the tenant. When this is set the helper will call the function to obtain
// the tenant, and if it isn't empty, it will use it to automatically filter the results by tenant, as well as to set
// automatically the tenant on new objects. The function can be of the following types:
//
//   - func() string
//   - func(context.Context) string
//   - func() (string, error)
//   - func(context.Context) (string, error)
//
// The Build method will verify that the function matches one of these signatures.
func (b *HelperBuilder) SetTenantFunc(value any) *HelperBuilder {
	b.tenantFunc = value
	return b
}

// SetProjectFunc sets the function that returns the project. When this is set the helper will call the function to
// obtain the project, and if it isn't empty, it will use it to automatically filter the results by project, as well
// as to set the project on new objects. The function can be of the following types:
//
//   - func() string
//   - func(context.Context) string
//   - func() (string, error)
//   - func(context.Context) (string, error)
//
// The Build method will verify that the function matches one of these signatures.
func (b *HelperBuilder) SetProjectFunc(value any) *HelperBuilder {
	b.projectFunc = value
	return b
}

// UseGetForStructuredOutput marks the given proto message types as requiring the Get RPC instead
// of List when fetching specific objects for structured output (yaml/json). Callers pass generated
// proto message pointers so that a proto rename produces a compile error rather than a silent
// dead entry.
func (b *HelperBuilder) UseGetForStructuredOutput(msgs ...proto.Message) *HelperBuilder {
	if b.getForStructuredOutputTypes == nil {
		b.getForStructuredOutputTypes = make(map[protoreflect.Name]bool)
	}
	for _, msg := range msgs {
		b.getForStructuredOutputTypes[msg.ProtoReflect().Descriptor().Name()] = true
	}
	return b
}

// Build uses the data stored in the builder to create a new reflection helper.
func (b *HelperBuilder) Build() (result Helper, err error) {
	// Check the parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}
	if b.connection == nil {
		err = errors.New("gRPC connection is mandatory")
		return
	}
	if len(b.packages) == 0 {
		err = errors.New("at least one package is mandatory")
		return
	}

	// Normalize the tenant function to a canonical signature:
	var tenantFunc func(context.Context) (string, error)
	if b.tenantFunc != nil {
		tenantFunc, err = NormalizeFunc[string](b.tenantFunc)
		if err != nil {
			return
		}
	}

	// Normalize the project function to a canonical signature:
	var projectFunc func(context.Context) (string, error)
	if b.projectFunc != nil {
		projectFunc, err = NormalizeFunc[string](b.projectFunc)
		if err != nil {
			return
		}
	}

	// Prepare the set of packages:
	packages := make(map[protoreflect.FullName]int, len(b.packages))
	for name, order := range b.packages {
		packages[protoreflect.FullName(name)] = order
	}

	// Create and populate the object:
	result = &helper{
		logger:                      b.logger,
		packages:                    packages,
		connection:                  b.connection,
		lockedEdits:                 b.lockedEdits,
		scanOnce:                    &sync.Once{},
		helpers:                     []objectHelper{},
		tenantFunc:                  tenantFunc,
		projectFunc:                 projectFunc,
		getForStructuredOutputTypes: b.getForStructuredOutputTypes,
	}
	return
}

func (h *helper) scanIfNeeded() {
	h.scanOnce.Do(func() {
		h.scan()
	})
}

func (h *helper) scan() {
	protoregistry.GlobalFiles.RangeFiles(h.scanFile)
	sort.Slice(
		h.helpers,
		func(i, j int) bool {
			helperI, helperJ := h.helpers[i], h.helpers[j]
			nameI, nameJ := helperI.descriptor.FullName(), helperJ.descriptor.FullName()
			pkgI, pkgJ := nameI.Parent(), nameJ.Parent()
			orderI, orderJ := h.packages[pkgI], h.packages[pkgJ]
			if orderI != orderJ {
				return orderI < orderJ
			}
			return nameI < nameJ
		},
	)
}

func (h *helper) scanFile(fileDesc protoreflect.FileDescriptor) bool {
	_, ok := h.packages[fileDesc.Package()]
	if !ok {
		h.logger.Debug(
			"Ignoring file because it isn't in the list of enabled packages",
			slog.String("file", fileDesc.Path()),
			slog.String("package", string(fileDesc.Package())),
		)
		return true
	}
	h.logger.Debug(
		"Scanning file",
		slog.String("file", fileDesc.Path()),
	)
	serviceDescs := fileDesc.Services()
	for i := range serviceDescs.Len() {
		h.scanService(serviceDescs.Get(i))
	}
	return true
}

func (h *helper) scanService(serviceDesc protoreflect.ServiceDescriptor) {
	// The service must have the get, list, create and delete methods. Update is optional because some
	// resources are intentionally immutable through the public API.
	h.logger.Debug(
		"Scanning service",
		slog.String("service", string(serviceDesc.FullName())),
	)
	methodDescs := serviceDesc.Methods()
	listDesc := methodDescs.ByName(listMethodName)
	if listDesc == nil {
		return
	}
	getDesc := methodDescs.ByName(getMethodName)
	if getDesc == nil {
		return
	}
	createDesc := methodDescs.ByName(createMethodName)
	if createDesc == nil {
		return
	}
	updateDesc := methodDescs.ByName(updateMethodName)
	deleteDesc := methodDescs.ByName(deleteMethodName)
	if deleteDesc == nil {
		return
	}

	// The request of the get method must have an `id` field:
	getRequestIdFieldDesc := h.getIdField(getDesc.Input())
	if getRequestIdFieldDesc == nil {
		return
	}

	// The response of the get method must have an `object` field:
	getResponseObjectFieldDesc := h.getObjectField(getDesc.Output())
	objectDesc := getResponseObjectFieldDesc.Message()

	// The request of the list method must have a `filter` field:
	listRequestFilterFieldDesc := h.getFilterField(listDesc.Input())
	if listRequestFilterFieldDesc == nil {
		return
	}

	// The request of the list method may have a `limit` field:
	listRequestLimitFieldDesc := h.getLimitField(listDesc.Input())

	// The response of the list method must have an `items` field:
	listResponseItemsFieldDesc := h.getItemsField(listDesc.Output())
	if listResponseItemsFieldDesc == nil {
		return
	}
	if listResponseItemsFieldDesc.Message() != objectDesc {
		return
	}

	// The response of the list method may have a `total` field:
	listResponseTotalFieldDesc := h.getTotalField(listDesc.Output())

	// The request and response of the `Crate` method must have an `object` message field:
	createRequestObjectFieldDesc := h.getObjectField(createDesc.Input())
	if createRequestObjectFieldDesc == nil {
		return
	}
	if createRequestObjectFieldDesc.Message() != objectDesc {
		return
	}
	createResponseObjectFieldDesc := h.getObjectField(createDesc.Output())
	if createResponseObjectFieldDesc == nil {
		return
	}
	if createResponseObjectFieldDesc.Message() != objectDesc {
		return
	}

	var updateRequestObjectFieldDesc, updateResponseObjectFieldDesc protoreflect.FieldDescriptor
	if updateDesc != nil {
		// The request and response of the `Update` method must have an `object` message field:
		updateRequestObjectFieldDesc = h.getObjectField(updateDesc.Input())
		if updateRequestObjectFieldDesc == nil {
			return
		}
		if updateRequestObjectFieldDesc.Message() != objectDesc {
			return
		}
		updateResponseObjectFieldDesc = h.getObjectField(updateDesc.Output())
		if updateResponseObjectFieldDesc == nil {
			return
		}
		if updateResponseObjectFieldDesc.Message() != objectDesc {
			return
		}
	}

	// The request of the `Delete` method must have an `id` string field:
	deleteRequestIdFieldDesc := h.getIdField(deleteDesc.Input())
	if deleteRequestIdFieldDesc == nil {
		return
	}

	// Create the object template:
	objectTemplate := h.makeTemplate(objectDesc)

	// Create templates for the request and response messages:
	getRequestTemplate, getResponseTemplate := h.makeMethodTemplates(getDesc)
	listRequestTemplate, listResponseTemplate := h.makeMethodTemplates(listDesc)
	createRequestTemplate, createResponseTemplate := h.makeMethodTemplates(createDesc)
	var updateRequestTemplate, updateResponseTemplate proto.Message
	if updateDesc != nil {
		updateRequestTemplate, updateResponseTemplate = h.makeMethodTemplates(updateDesc)
	}
	deleteRequestTemplate, deleteResponseTemplate := h.makeMethodTemplates(deleteDesc)

	// Calculate the singular and pluran names:
	objectName := string(objectDesc.Name())
	objectNameSingular := strings.ToLower(objectName)
	objectNamePlural := strings.ToLower(flect.Pluralize(objectName))

	// Get the descriptors of the fields of the object:
	objectFields := objectDesc.Fields()
	idFieldDesc := objectFields.ByName(idFieldName)
	metadataFieldDesc := objectFields.ByName(metadataFieldName)

	// Determine if the object is project-scoped by checking if its metadata has a "project" field.
	// Platform-scoped types (e.g. Tenant, Role) share the same Metadata message but are not
	// conceptually project-scoped — exclude them so that List does not inject a project filter
	// that would hide these resources when a project is selected.
	projectScoped := false
	if metadataFieldDesc != nil && !platformScopedTypes[objectDesc.Name()] &&
		!nonProjectScopedTypes[objectDesc.Name()] {
		metadataMsg := metadataFieldDesc.Message()
		if metadataMsg != nil && metadataMsg.Fields().ByName(projectFieldName) != nil {
			projectScoped = true
		}
	}

	// This is a supported object type:
	helper := objectHelper{
		parent:                    h,
		descriptor:                objectDesc,
		serviceName:               serviceDesc.FullName(),
		idField:                   idFieldDesc,
		metadataField:             metadataFieldDesc,
		singular:                  objectNameSingular,
		plural:                    objectNamePlural,
		tenantScoped:              !platformScopedTypes[objectDesc.Name()],
		projectScoped:             projectScoped,
		useGetForStructuredOutput: h.getForStructuredOutputTypes[objectDesc.Name()],
		template:                  objectTemplate,
		get: getInfo{
			methodInfo: methodInfo{
				path:     h.makeMethodPath(getDesc),
				request:  getRequestTemplate,
				response: getResponseTemplate,
			},
			id:     getRequestIdFieldDesc,
			object: getResponseObjectFieldDesc,
		},
		list: listInfo{
			methodInfo: methodInfo{
				path:     h.makeMethodPath(listDesc),
				request:  listRequestTemplate,
				response: listResponseTemplate,
			},
			filter: listRequestFilterFieldDesc,
			limit:  listRequestLimitFieldDesc,
			items:  listResponseItemsFieldDesc,
			total:  listResponseTotalFieldDesc,
		},
		create: createInfo{
			methodInfo: methodInfo{
				path:     h.makeMethodPath(createDesc),
				request:  createRequestTemplate,
				response: createResponseTemplate,
			},
			in:  createRequestObjectFieldDesc,
			out: createResponseObjectFieldDesc,
		},
		delete: deleteInfo{
			methodInfo: methodInfo{
				path:     h.makeMethodPath(deleteDesc),
				request:  deleteRequestTemplate,
				response: deleteResponseTemplate,
			},
			id: deleteRequestIdFieldDesc,
		},
	}
	if updateDesc != nil {
		helper.update = updateInfo{
			path:     h.makeMethodPath(updateDesc),
			request:  updateRequestTemplate,
			response: updateResponseTemplate,
			in:       updateRequestObjectFieldDesc,
			out:      updateResponseObjectFieldDesc,
		}
	}
	h.helpers = append(h.helpers, helper)
}

func (h *helper) getIdField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(idFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() != protoreflect.Optional {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.StringKind {
		return nil
	}
	return fieldDesc
}

func (h *helper) getObjectField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(objectFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() != protoreflect.Optional {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.MessageKind {
		return nil
	}
	return fieldDesc
}

func (h *helper) getFilterField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(filterFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() == protoreflect.Repeated {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.StringKind {
		return nil
	}
	return fieldDesc
}

func (h *helper) getLimitField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(limitFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() == protoreflect.Repeated {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.Int32Kind {
		return nil
	}
	return fieldDesc
}

func (h *helper) getItemsField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(itemsFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() != protoreflect.Repeated {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.MessageKind {
		return nil
	}
	return fieldDesc
}

func (h *helper) getTotalField(messageDesc protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	fieldDesc := messageDesc.Fields().ByName(totalFieldName)
	if fieldDesc == nil {
		return nil
	}
	if fieldDesc.Cardinality() == protoreflect.Repeated {
		return nil
	}
	if fieldDesc.Kind() != protoreflect.Int32Kind {
		return nil
	}
	return fieldDesc
}

func (h *helper) Names() []string {
	h.scanIfNeeded()
	results := make([]string, len(h.helpers))
	for i, objectInfo := range h.helpers {
		results[i] = string(objectInfo.descriptor.FullName())
	}
	return results
}

func (h *helper) Singulars() []string {
	h.scanIfNeeded()
	set := make(map[string]bool, len(h.helpers))
	for _, objectInfo := range h.helpers {
		set[objectInfo.singular] = true
	}
	results := maps.Keys(set)
	sort.Strings(results)
	return results
}

func (h *helper) Plurals() []string {
	h.scanIfNeeded()
	set := make(map[string]bool, len(h.helpers))
	for _, objectInfo := range h.helpers {
		set[objectInfo.plural] = true
	}
	results := maps.Keys(set)
	sort.Strings(results)
	return results
}

func (h *helper) Lookup(objectType string) ObjectHelper {
	h.scanIfNeeded()
	for _, objectInfo := range h.helpers {
		if objectType == string(objectInfo.descriptor.FullName()) {
			return &objectInfo
		}
		if strings.EqualFold(objectType, objectInfo.singular) {
			return &objectInfo
		}
		if strings.EqualFold(objectType, objectInfo.plural) {
			return &objectInfo
		}
	}
	return nil
}

func (h *helper) makeMethodPath(methodDesc protoreflect.MethodDescriptor) string {
	return fmt.Sprintf("/%s/%s", methodDesc.FullName().Parent(), methodDesc.Name())
}

func (h *helper) makeMethodTemplates(methodDesc protoreflect.MethodDescriptor) (requestTemplate,
	responseTemplate proto.Message) {
	requestTemplate = h.makeTemplate(methodDesc.Input())
	responseTemplate = h.makeTemplate(methodDesc.Output())
	return
}

func (h *helper) makeTemplate(messageDesc protoreflect.MessageDescriptor) proto.Message {
	messageType, err := protoregistry.GlobalTypes.FindMessageByName(messageDesc.FullName())
	if err != nil {
		panic(err)
	}
	return messageType.New().Interface()
}

// objectHelper is the default implementation of the ObjectHelper interface.
type objectHelper struct {
	parent                    *helper
	descriptor                protoreflect.MessageDescriptor
	serviceName               protoreflect.FullName
	singular                  string
	plural                    string
	tenantScoped              bool
	projectScoped             bool
	useGetForStructuredOutput bool
	template                  proto.Message
	list                      listInfo
	get                       getInfo
	create                    createInfo
	update                    updateInfo
	delete                    deleteInfo
	idField                   protoreflect.FieldDescriptor
	metadataField             protoreflect.FieldDescriptor
}

type methodInfo struct {
	path     string
	request  proto.Message
	response proto.Message
}

type getInfo struct {
	methodInfo
	id     protoreflect.FieldDescriptor
	object protoreflect.FieldDescriptor
}

type listInfo struct {
	methodInfo
	filter protoreflect.FieldDescriptor
	limit  protoreflect.FieldDescriptor
	items  protoreflect.FieldDescriptor
	total  protoreflect.FieldDescriptor
}

type createInfo struct {
	methodInfo
	in  protoreflect.FieldDescriptor
	out protoreflect.FieldDescriptor
}

type updateInfo struct {
	methodInfo
	in  protoreflect.FieldDescriptor
	out protoreflect.FieldDescriptor
}

type deleteInfo struct {
	methodInfo
	id protoreflect.FieldDescriptor
}

func (h *objectHelper) Descriptor() protoreflect.MessageDescriptor {
	return h.descriptor
}

func (h *objectHelper) Instance() proto.Message {
	return proto.Clone(h.template)
}

func (h *objectHelper) ServiceName() protoreflect.FullName {
	return h.serviceName
}

func (h *objectHelper) FullName() protoreflect.FullName {
	return h.descriptor.FullName()
}

func (h *objectHelper) String() string {
	return string(h.descriptor.FullName())
}

func (h *objectHelper) Singular() string {
	return h.singular
}

func (h *objectHelper) Plural() string {
	return h.plural
}

type ListOptions struct {
	Filter string
	Limit  int32
}

type ListResult struct {
	Items []proto.Message
	Total int32
}

type UpdateResult struct {
	Object   proto.Message
	Warnings []string
}

func (h *objectHelper) List(ctx context.Context, options ListOptions) (result ListResult, err error) {
	filter := options.Filter

	// Inject tenant filter from tenant function if needed:
	if h.IsTenantScoped() && h.parent.tenantFunc != nil {
		var tenant string
		tenant, err = h.parent.tenantFunc(ctx)
		if err != nil {
			return
		}
		if tenant != "" {
			tenantFilter := fmt.Sprintf("this.metadata.tenant == %q", tenant)
			if filter != "" {
				filter = fmt.Sprintf("%s && (%s)", tenantFilter, filter)
			} else {
				filter = tenantFilter
			}
		}
	}

	// Inject project filter from project function if needed:
	if h.IsProjectScoped() && h.parent.projectFunc != nil {
		var project string
		project, err = h.parent.projectFunc(ctx)
		if err != nil {
			return
		}
		if project != "" {
			projectFilter := fmt.Sprintf("this.metadata.project == %q", project)
			if filter != "" {
				filter = fmt.Sprintf("%s && (%s)", projectFilter, filter)
			} else {
				filter = projectFilter
			}
		}
	}

	request := proto.Clone(h.list.request)
	if filter != "" {
		request.ProtoReflect().Set(h.list.filter, protoreflect.ValueOfString(filter))
	}
	if options.Limit > 0 && h.list.limit != nil {
		request.ProtoReflect().Set(h.list.limit, protoreflect.ValueOfInt32(options.Limit))
	}
	response := proto.Clone(h.list.response)
	err = h.parent.connection.Invoke(ctx, h.list.path, request, response)
	if err != nil {
		return
	}
	list := response.ProtoReflect().Get(h.list.items).List()
	result.Items = make([]proto.Message, list.Len())
	for i := range list.Len() {
		result.Items[i] = list.Get(i).Message().Interface()
	}
	if h.list.total != nil {
		result.Total = int32(response.ProtoReflect().Get(h.list.total).Int()) // #nosec G115 -- proto int32 field
	} else {
		result.Total = int32(len(result.Items)) // #nosec G115 -- bounded by MaxLimit
	}
	return
}

func (h *objectHelper) Get(ctx context.Context, id string) (result proto.Message, err error) {
	request := proto.Clone(h.get.request)
	h.setId(request, h.get.id, id)
	response := proto.Clone(h.get.response)
	err = h.parent.connection.Invoke(ctx, h.get.path, request, response)
	if err != nil {
		return
	}
	result = h.getObject(response, h.get.object)
	return
}

func (h *objectHelper) GetId(object proto.Message) string {
	return object.ProtoReflect().Get(h.idField).String()
}

func (h *objectHelper) GetName(object proto.Message) string {
	return h.GetMetadata(object).GetName()
}

func (h *objectHelper) GetMetadata(object proto.Message) Metadata {
	return object.ProtoReflect().Get(h.metadataField).Message().Interface().(Metadata)
}

func (h *objectHelper) Create(ctx context.Context, object proto.Message) (result proto.Message, err error) {
	request := proto.Clone(h.create.request)
	h.setObject(request, h.create.in, object)
	response := proto.Clone(h.create.response)
	err = h.parent.connection.Invoke(ctx, h.create.path, request, response)
	if err != nil {
		err = fmt.Errorf("failed to create object: %w", err)
	}
	result = h.getObject(response, h.create.out)
	return
}

func (h *objectHelper) IsUpdatable() bool {
	return h.update.path != ""
}

func (h *objectHelper) Update(ctx context.Context, object proto.Message) (result UpdateResult, err error) {
	if !h.IsUpdatable() {
		err = grpcstatus.Errorf(codes.FailedPrecondition, "object type %q is immutable; updates are not supported", h.FullName())
		return
	}
	request := proto.Clone(h.update.request)
	h.setObject(request, h.update.in, object)
	response := proto.Clone(h.update.response)
	err = h.parent.connection.Invoke(ctx, h.update.path, request, response)
	if err != nil {
		err = fmt.Errorf("failed to update object: %w", err)
		return
	}
	result.Object = h.getObject(response, h.update.out)
	if warningResponse, ok := response.(interface{ GetWarnings() []string }); ok {
		result.Warnings = warningResponse.GetWarnings()
	}
	return
}

func (h *objectHelper) UpdateWithMask(ctx context.Context, original, edited proto.Message) (result UpdateResult, err error) {
	if !h.IsUpdatable() {
		err = grpcstatus.Errorf(codes.FailedPrecondition, "object type %q is immutable; updates are not supported", h.FullName())
		return
	}

	// Compute the diff and build the update mask
	mask, err := computeUpdateMask(original, edited)
	if err != nil {
		err = fmt.Errorf("failed to compute update mask: %w", err)
		return
	}

	request := proto.Clone(h.update.request)
	if h.parent.lockedEdits {
		edited, err = lockedEdit(request, original, edited, mask)
		if err != nil {
			return
		}
	}
	h.setObject(request, h.update.in, edited)

	// Set the update_mask field
	maskField := request.ProtoReflect().Descriptor().Fields().ByName("update_mask")
	if maskField != nil && maskField.Kind() == protoreflect.MessageKind {
		request.ProtoReflect().Set(maskField, protoreflect.ValueOfMessage(mask.ProtoReflect()))
	}

	response := proto.Clone(h.update.response)
	err = h.parent.connection.Invoke(ctx, h.update.path, request, response)
	if err != nil {
		err = fmt.Errorf("failed to update object: %w", err)
		return
	}
	result.Object = h.getObject(response, h.update.out)
	if warningResponse, ok := response.(interface{ GetWarnings() []string }); ok {
		result.Warnings = warningResponse.GetWarnings()
	}
	return
}

func (h *objectHelper) Delete(ctx context.Context, id string) error {
	request := proto.Clone(h.delete.request)
	h.setId(request, h.delete.id, id)
	response := proto.Clone(h.delete.response)
	return h.parent.connection.Invoke(ctx, h.delete.path, request, response)
}

// tenantFieldName is the name of the tenant field in the metadata message.
const tenantFieldName = protoreflect.Name("tenant")

// SetTenant sets the tenant field on the object's metadata. If the metadata submessage does not
// exist it is created.
func (h *objectHelper) SetTenant(object proto.Message, tenant string) {
	metadata := object.ProtoReflect().Mutable(h.metadataField).Message()
	field := metadata.Descriptor().Fields().ByName(tenantFieldName)
	if field != nil {
		metadata.Set(field, protoreflect.ValueOfString(tenant))
	}
}

// GetTenant returns the tenant field from the object's metadata.
func (h *objectHelper) GetTenant(object proto.Message) string {
	return ResolveFieldPathOr(object, "metadata.tenant", "")
}

// IsTenantScoped returns true if this resource type is scoped to a tenant.
func (h *objectHelper) IsTenantScoped() bool {
	return h.tenantScoped
}

// projectFieldName is the name of the project field in the metadata message.
const projectFieldName = protoreflect.Name("project")

// SetProject sets the project field on the object's metadata. If the metadata submessage does not
// exist it is created.
func (h *objectHelper) SetProject(object proto.Message, project string) {
	metadata := object.ProtoReflect().Mutable(h.metadataField).Message()
	field := metadata.Descriptor().Fields().ByName(projectFieldName)
	if field != nil {
		metadata.Set(field, protoreflect.ValueOfString(project))
	}
}

// GetProject returns the project field from the object's metadata.
func (h *objectHelper) GetProject(object proto.Message) string {
	return ResolveFieldPathOr(object, "metadata.project", "")
}

// IsProjectScoped returns true if this resource type has a project field in its metadata.
func (h *objectHelper) IsProjectScoped() bool {
	return h.projectScoped
}

// UseGetForStructuredOutput returns true if the Get RPC should be used instead of List when
// fetching specific objects for structured output (yaml/json). Configured via the HelperBuilder.
func (h *objectHelper) UseGetForStructuredOutput() bool {
	return h.useGetForStructuredOutput
}

func (h *objectHelper) setId(message proto.Message, field protoreflect.FieldDescriptor, value string) {
	message.ProtoReflect().Set(field, protoreflect.ValueOfString(value))
}

func (h *objectHelper) setObject(message proto.Message, field protoreflect.FieldDescriptor, value proto.Message) {
	message.ProtoReflect().Set(field, protoreflect.ValueOfMessage(value.ProtoReflect()))
}

func (h *objectHelper) getObject(message proto.Message, field protoreflect.FieldDescriptor) proto.Message {
	return message.ProtoReflect().Get(field).Message().Interface()
}

// Frequently used names:
const (
	// Methods:
	createMethodName = protoreflect.Name("Create")
	deleteMethodName = protoreflect.Name("Delete")
	getMethodName    = protoreflect.Name("Get")
	listMethodName   = protoreflect.Name("List")
	updateMethodName = protoreflect.Name("Update")

	// Fields:
	filterFieldName   = protoreflect.Name("filter")
	idFieldName       = protoreflect.Name("id")
	itemsFieldName    = protoreflect.Name("items")
	limitFieldName    = protoreflect.Name("limit")
	metadataFieldName = protoreflect.Name("metadata")
	objectFieldName   = protoreflect.Name("object")
	totalFieldName    = protoreflect.Name("total")
)

// Send only changed top-level spec fields or editable metadata. Unrelated
// fields (including reference lookups) must not participate in the update.
// Nested messages are replaced atomically under the original version lock.
func lockedEdit(request, original, edited proto.Message, mask *fieldmaskpb.FieldMask) (proto.Message, error) {
	lock, ok := request.(interface{ SetLock(bool) })
	id := ResolveFieldPathOr(original, "id", "")
	// New rows start at version zero. Require stored metadata, not a positive
	// version, and keep the optimistic lock even on the first edit.
	metadata, found := ResolveFieldPath[protoreflect.Message](original, "metadata")
	version := ResolveFieldPathOr(original, "metadata.version", int32(-1))
	if !ok || id == "" || !found || !metadata.IsValid() || version < 0 || len(mask.Paths) == 0 {
		return nil, errors.New("expected a changed, versioned workload")
	}
	lock.SetLock(true)
	sparse := original.ProtoReflect().New()
	sparse.Set(sparse.Descriptor().Fields().ByName("id"), protoreflect.ValueOfString(id))
	meta := sparse.Mutable(sparse.Descriptor().Fields().ByName("metadata")).Message()
	meta.Set(meta.Descriptor().Fields().ByName("version"), protoreflect.ValueOfInt32(version))
	fields := map[string]bool{}
	for _, path := range mask.Paths {
		parts := strings.Split(path, ".")
		if len(parts) < 2 || parts[0] != "spec" && path != "metadata.labels" && path != "metadata.annotations" && path != "metadata.description" {
			return nil, fmt.Errorf("cannot edit %s on a delegated workload", path)
		}
		parent := sparse.Descriptor().Fields().ByName(protoreflect.Name(parts[0]))
		field := parent.Message().Fields().ByName(protoreflect.Name(parts[1]))
		src := edited.ProtoReflect().Get(parent).Message()
		if src.Has(field) {
			sparse.Mutable(parent).Message().Set(field, src.Get(field))
		}
		fields[parts[0]+"."+parts[1]] = true
	}
	mask.Paths = maps.Keys(fields)
	sort.Strings(mask.Paths)
	return sparse.Interface(), nil
}

// computeUpdateMask compares two proto messages and returns a FieldMask containing the paths
// of all fields that differ between them.
func computeUpdateMask(original, edited proto.Message) (*fieldmaskpb.FieldMask, error) {
	var paths []string
	collectChangedPaths(original.ProtoReflect(), edited.ProtoReflect(), nil, &paths)
	return &fieldmaskpb.FieldMask{Paths: paths}, nil
}

// collectChangedPaths recursively compares two messages and collects paths of changed fields.
func collectChangedPaths(original, edited protoreflect.Message, pathPrefix []string, paths *[]string) {
	edited.Range(func(fd protoreflect.FieldDescriptor, editedVal protoreflect.Value) bool {
		fieldPath := append(pathPrefix, string(fd.Name()))

		if !original.Has(fd) {
			// Field is set in edited but not in original
			*paths = append(*paths, strings.Join(fieldPath, "."))
			return true
		}

		originalVal := original.Get(fd)

		// Compare values based on field kind
		if fd.IsList() {
			if !equalLists(originalVal.List(), editedVal.List(), fd) {
				*paths = append(*paths, strings.Join(fieldPath, "."))
			}
		} else if fd.IsMap() {
			if !equalMaps(originalVal.Map(), editedVal.Map(), fd) {
				*paths = append(*paths, strings.Join(fieldPath, "."))
			}
		} else if fd.Kind() == protoreflect.MessageKind {
			// ClusterVersion references are replaced as a whole by the cluster
			// update API; descendant paths such as spec.version.name are rejected.
			if isAtomicClusterVersionField(fd) {
				if !proto.Equal(originalVal.Message().Interface(), editedVal.Message().Interface()) {
					*paths = append(*paths, strings.Join(fieldPath, "."))
				}
			} else {
				// Recursively compare nested messages
				collectChangedPaths(originalVal.Message(), editedVal.Message(), fieldPath, paths)
			}
		} else {
			// Scalar field - compare values
			if !originalVal.Equal(editedVal) {
				*paths = append(*paths, strings.Join(fieldPath, "."))
			}
		}

		return true
	})

	// Check for fields that were cleared (present in original but not in edited)
	original.Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if !edited.Has(fd) {
			fieldPath := append(pathPrefix, string(fd.Name()))
			*paths = append(*paths, strings.Join(fieldPath, "."))
		}
		return true
	})
}

func isAtomicClusterVersionField(fd protoreflect.FieldDescriptor) bool {
	switch fd.FullName() {
	case "osac.public.v1.ClusterSpec.version", "osac.private.v1.ClusterSpec.version":
		return true
	default:
		return false
	}
}

// equalLists compares two protoreflect lists for equality.
func equalLists(a, b protoreflect.List, fd protoreflect.FieldDescriptor) bool {
	if a.Len() != b.Len() {
		return false
	}
	for i := 0; i < a.Len(); i++ {
		if !a.Get(i).Equal(b.Get(i)) {
			return false
		}
	}
	return true
}

// equalMaps compares two protoreflect maps for equality.
func equalMaps(a, b protoreflect.Map, fd protoreflect.FieldDescriptor) bool {
	if a.Len() != b.Len() {
		return false
	}
	equal := true
	a.Range(func(k protoreflect.MapKey, v protoreflect.Value) bool {
		if !b.Has(k) {
			equal = false
			return false
		}
		if !v.Equal(b.Get(k)) {
			equal = false
			return false
		}
		return true
	})
	return equal
}

// platformScopedTypes lists the resource types that are NOT scoped to a tenant. Types not listed
// here default to tenant-scoped, which means they get automatic tenant filter injection on List,
// automatic tenant field setting on generic Create, and the TENANT column in table output. Keyed
// by short message name so that public and private API variants are handled automatically.
var platformScopedTypes = map[protoreflect.Name]bool{
	"BillingAccount":   true,
	"Capabilities":     true,
	"ClusterVersion":   true,
	"ConsoleSession":   true,
	"ExternalIPPool":   true,
	"Hub":              true,
	"IdentityProvider": true,
	"InstanceType":     true,
	"NetworkClass":     true,
	"Role":             true,
	"StorageBackend":   true,
	"StorageTier":      true,
	"Tenant":           true,
	"User":             true,
}

// nonProjectScopedTypes are tenant-scoped resources whose metadata still has a project field,
// but which are not associated with any project.
var nonProjectScopedTypes = map[protoreflect.Name]bool{
	"RoleBinding":             true,
	"ServiceAccount":          true,
	"TenantBillingAssignment": true,
}
