/*
Copyright (c) 2025 Red Hat, Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package logging

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	grpcpeer "google.golang.org/grpc/peer"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// InterceptorBuilder contains the data and logic needed to build an interceptor that writes to the log the details of
// calls. Don't create instances of this type directly, use the NewInterceptor function instead.
type InterceptorBuilder struct {
	logger  *slog.Logger
	headers bool
	bodies  bool
	redact  bool
	flags   *pflag.FlagSet
}

// Interceptor contains the data needed by the Interceptor, like the logger and settings.
type Interceptor struct {
	logger  *slog.Logger
	headers bool
	bodies  bool
	redact  bool
}

// NewInterceptor creates a builder that can then be used to configure and create a logging interceptor.
func NewInterceptor() *InterceptorBuilder {
	return &InterceptorBuilder{
		redact: true,
	}
}

// SetLogger sets the logger that will be used to write to the log. This is mandatory.
func (b *InterceptorBuilder) SetLogger(value *slog.Logger) *InterceptorBuilder {
	b.logger = value
	return b
}

// SetHeaders indicates if headers should be included in log messages. The default is to not include them.
func (b *InterceptorBuilder) SetHeaders(value bool) *InterceptorBuilder {
	b.headers = value
	return b
}

// SetBodies indicates if details about the request and response bodies should be included in log messages. The default
// is to not include them.
func (b *InterceptorBuilder) SetBodies(value bool) *InterceptorBuilder {
	b.bodies = value
	return b
}

// SetRedact indicates if security sensitive information should be redacted. The default is true.
func (b *InterceptorBuilder) SetRedact(value bool) *InterceptorBuilder {
	b.redact = value
	return b
}

// SetFlags sets the command line flags that should be used to configure the interceptor. This is optional.
func (b *InterceptorBuilder) SetFlags(flags *pflag.FlagSet) *InterceptorBuilder {
	b.flags = flags
	if flags != nil {
		if flags.Changed(headersFlagName) {
			value, err := flags.GetBool(headersFlagName)
			if err == nil {
				b.SetHeaders(value)
			}
		}
		if flags.Changed(bodiesFlagName) {
			value, err := flags.GetBool(bodiesFlagName)
			if err == nil {
				b.SetBodies(value)
			}
		}
	}
	return b
}

// Build uses the data stored in the builder to create and configure a new interceptor.
func (b *InterceptorBuilder) Build() (result *Interceptor, err error) {
	// Check parameters:
	if b.logger == nil {
		err = errors.New("logger is mandatory")
		return
	}

	// Create and populate the object:
	result = &Interceptor{
		logger:  b.logger,
		headers: b.headers,
		bodies:  b.bodies,
		redact:  b.redact,
	}
	return
}

// UnaryServer is the unary server interceptor function.
func (i *Interceptor) UnaryServer(ctx context.Context, request any, info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler) (response any, err error) {
	// Ignore reflection and health check calls:
	if i.isIgnoredMethod(info.FullMethod) {
		response, err = handler(ctx, request)
		return
	}

	// The processing here is expensive, so better if we avoid it completely when debug is disabled:
	if !i.logger.Enabled(ctx, slog.LevelDebug) {
		response, err = handler(ctx, request)
		i.logPrivateMutation(ctx, info.FullMethod, request, err)
		return
	}

	// Get the time before calling the handler so that we can later compute the duration of the call:
	timeBefore := time.Now()
	customerNetworkMethod := isCustomerNetworkMethod(info.FullMethod)
	catalogMethod := isCatalogItemsMethod(info.FullMethod)
	logBodies := i.bodies && !customerNetworkMethod && !catalogMethod

	// Write the details of the request:
	methodField := slog.String("method", info.FullMethod)
	requestFields := []any{
		methodField,
	}
	peerInfo, ok := grpcpeer.FromContext(ctx)
	if ok {
		peerAddr := peerInfo.Addr
		if peerAddr != nil {
			peerAddrField := slog.String("address", peerAddr.String())
			requestFields = append(requestFields, peerAddrField)
		}
	}
	if i.headers {
		md, ok := metadata.FromIncomingContext(ctx)
		if ok {
			if i.redact {
				md = i.redactMD(md)
			}
			mdField := slog.Any("metadata", md)
			requestFields = append(requestFields, mdField)
		}
	}
	if logBodies && request != nil {
		bodyField, ok := i.dumpMessage(ctx, "request", request)
		if ok {
			requestFields = append(requestFields, bodyField)
		}
	}
	i.logger.DebugContext(ctx, "Received unary request", requestFields...)

	// Call the handler:
	response, err = handler(ctx, request)

	// Write the details of the response:
	timeElapsed := time.Since(timeBefore)
	timeField := slog.Duration("duration", timeElapsed)
	codeField := slog.String("code", grpcstatus.Code(err).String())
	responseFields := []any{
		methodField,
		timeField,
		codeField,
	}
	if logBodies && response != nil {
		bodyField, ok := i.dumpMessage(ctx, "response", response)
		if ok {
			responseFields = append(responseFields, bodyField)
		}
	}
	if err != nil && !customerNetworkMethod && !catalogMethod {
		loggedError := err
		if i.redact && isComputeInstancesListMethod(info.FullMethod) {
			loggedError = errors.New(redactMark)
		}
		errField := slog.Any("error", loggedError)
		responseFields = append(responseFields, errField)
	}
	i.logger.DebugContext(ctx, "Sent unary response", responseFields...)
	i.logPrivateMutation(ctx, info.FullMethod, request, err)

	return
}

// StreamServer is the stream server interceptor function.
func (i *Interceptor) StreamServer(server any, stream grpc.ServerStream, info *grpc.StreamServerInfo,
	handler grpc.StreamHandler) error {
	// Ignore reflection and health check calls:
	if i.isIgnoredMethod(info.FullMethod) {
		return handler(server, stream)
	}

	// The processing here is expensive, so better if we avoid it completely when debug is disabled:
	ctx := stream.Context()
	if !i.logger.Enabled(ctx, slog.LevelDebug) {
		return handler(server, stream)
	}

	// Get the time before calling the handler so that we can later compute the duration of the call:
	timeBefore := time.Now()

	// Write the details of the request:
	methodField := slog.String("method", info.FullMethod)
	requestFields := []any{
		methodField,
	}
	peerInfo, ok := grpcpeer.FromContext(ctx)
	if ok {
		peerAddr := peerInfo.Addr
		if peerAddr != nil {
			peerAddrField := slog.String("address", peerAddr.String())
			requestFields = append(requestFields, peerAddrField)
		}
	}
	if i.headers {
		md, ok := metadata.FromIncomingContext(ctx)
		if ok {
			if i.redact {
				md = i.redactMD(md)
			}
			mdField := slog.Any("metadata", md)
			requestFields = append(requestFields, mdField)
		}
	}
	i.logger.DebugContext(ctx, "Received stream start request", requestFields...)

	// Wrap the stream so that we can log the details of the messages exchanged:
	stream = &interceptorServerStream{
		parent: i,
		logger: i.logger,
		stream: stream,
	}
	err := handler(server, stream)

	// Write the details of the response:
	timeElapsed := time.Since(timeBefore)
	timeField := slog.Duration("duration", timeElapsed)
	responseFields := []any{
		methodField,
		timeField,
	}
	if err != nil {
		errField := slog.Any("error", err)
		responseFields = append(responseFields, errField)
	}
	i.logger.DebugContext(ctx, "Sent stream stop response", responseFields...)

	return err
}

// UnaryClient is the unary client interceptor function.
func (i *Interceptor) UnaryClient(ctx context.Context, method string, request, response any,
	conn *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	// Ignore reflection and health check calls:
	if i.isIgnoredMethod(method) {
		return invoker(ctx, method, request, response, conn, opts...)
	}

	// The processing here is expensive, so better if we avoid it completely when debug is disabled:
	if !i.logger.Enabled(ctx, slog.LevelDebug) {
		return invoker(ctx, method, request, response, conn, opts...)
	}

	// Get the time before calling the invoker so that we can later compute the duration of the call:
	timeBefore := time.Now()
	customerNetworkMethod := isCustomerNetworkMethod(method)
	catalogMethod := isCatalogItemsMethod(method)
	logBodies := i.bodies && !customerNetworkMethod && !catalogMethod

	// Write the details of the request:
	methodField := slog.String("method", method)
	target := conn.Target()
	if i.redact {
		target = redactMark
	}
	targetField := slog.String("target", target)
	requestFields := []any{
		methodField,
		targetField,
	}
	if i.headers {
		md, ok := metadata.FromOutgoingContext(ctx)
		if ok {
			if i.redact {
				md = i.redactMD(md)
			}
			mdField := slog.Any("metadata", md)
			requestFields = append(requestFields, mdField)
		}
	}
	if logBodies && request != nil {
		bodyField, ok := i.dumpMessage(ctx, "request", request)
		if ok {
			requestFields = append(requestFields, bodyField)
		}
	}
	i.logger.DebugContext(ctx, "Sending unary request", requestFields...)

	// Call the invoker:
	err := invoker(ctx, method, request, response, conn, opts...)

	// Write the details of the response:
	timeElapsed := time.Since(timeBefore)
	timeField := slog.Duration("duration", timeElapsed)
	responseFields := []any{
		methodField,
		targetField,
		timeField,
	}
	status, ok := grpcstatus.FromError(err)
	if ok {
		codeField := slog.String("code", status.Code().String())
		responseFields = append(responseFields, codeField)
		if !customerNetworkMethod && !catalogMethod {
			redactStatus := i.redact && isComputeInstancesListMethod(method)
			message := status.Message()
			if message != "" {
				if redactStatus {
					message = redactMark
				}
				messageField := slog.String("message", message)
				responseFields = append(responseFields, messageField)
			}
			details := status.Details()
			if len(details) > 0 {
				if redactStatus {
					details = []any{redactMark}
				}
				detailsField := slog.Any("details", details)
				responseFields = append(responseFields, detailsField)
			}
		}
	} else if customerNetworkMethod || catalogMethod {
		codeField := slog.String("code", grpcstatus.Code(err).String())
		responseFields = append(responseFields, codeField)
	} else {
		errField := slog.Any("error", err)
		responseFields = append(responseFields, errField)
	}
	if logBodies && response != nil {
		bodyField, ok := i.dumpMessage(ctx, "response", response)
		if ok {
			responseFields = append(responseFields, bodyField)
		}
	}
	i.logger.DebugContext(ctx, "Received unary response", responseFields...)

	return err
}

// isCatalogItemsMethod reports whether a method belongs to a catalog API.
func isCatalogItemsMethod(method string) bool {
	return strings.Contains(method, "CatalogItems/")
}

func isComputeInstancesListMethod(method string) bool {
	return strings.HasSuffix(method, "ComputeInstances/List")
}

// isPrivateMutationMethod reports whether a method is a mutating call of the private API, which is always logged at
// INFO.
func isPrivateMutationMethod(method string) bool {
	if !strings.HasPrefix(method, "/osac.private.v1.") {
		return false
	}
	return strings.HasSuffix(method, "/Delete") || strings.HasSuffix(method, "/Update") ||
		strings.HasSuffix(method, "/Signal")
}

// logPrivateMutation writes the method, object identifier and result code of a mutating private API call at INFO. It
// logs nothing else from the request, so request bodies never reach the log.
func (i *Interceptor) logPrivateMutation(ctx context.Context, method string, request any, err error) {
	if !isPrivateMutationMethod(method) {
		return
	}
	i.logger.InfoContext(ctx, "Processed private mutation",
		slog.String("method", method),
		slog.String("id", requestObjectID(request)),
		slog.String("code", grpcstatus.Code(err).String()),
	)
}

// requestObjectID returns the identifier of the object a request refers to: the id of a Delete or Signal request, or
// the id of the object carried by an Update request. It returns an empty string when the request has neither.
func requestObjectID(request any) string {
	message, ok := request.(proto.Message)
	if !ok {
		return ""
	}
	fields := message.ProtoReflect()
	if id := messageID(fields); id != "" {
		return id
	}
	objectField := fields.Descriptor().Fields().ByName("object")
	if objectField == nil || objectField.Kind() != protoreflect.MessageKind || !fields.Has(objectField) {
		return ""
	}
	return messageID(fields.Get(objectField).Message())
}

// messageID returns the value of the string field named id of a message, or an empty string if it has none.
func messageID(message protoreflect.Message) string {
	field := message.Descriptor().Fields().ByName("id")
	if field == nil || field.Kind() != protoreflect.StringKind {
		return ""
	}
	return message.Get(field).String()
}

// StreamClient is the stream client interceptor function.
func (i *Interceptor) StreamClient(ctx context.Context, desc *grpc.StreamDesc, conn *grpc.ClientConn, method string,
	streamer grpc.Streamer, opts ...grpc.CallOption) (stream grpc.ClientStream, err error) {
	// Ignore reflection and health check calls:
	if i.isIgnoredMethod(method) {
		return streamer(ctx, desc, conn, method, opts...)
	}

	// The processing here is expensive, so better if we avoid it completely when debug is disabled:
	if !i.logger.Enabled(ctx, slog.LevelDebug) {
		return streamer(ctx, desc, conn, method, opts...)
	}

	// Wrap the stream so that we can log the details of the messages exchanged:
	stream, err = streamer(ctx, desc, conn, method, opts...)
	if err != nil {
		return
	}
	stream = &interceptorClientStream{
		parent: i,
		logger: i.logger,
		stream: stream,
	}
	return
}

func (i *Interceptor) isIgnoredMethod(method string) bool {
	return strings.HasPrefix(method, "/grpc.reflection.") || strings.HasPrefix(method, "/grpc.health.")
}

// redactMetadata generates a copy of the given metadata that doesn't contain security sensitive data, like
// authentication credentials.
func (i *Interceptor) redactMD(md metadata.MD) metadata.MD {
	result := make(metadata.MD)
	for key, values := range md {
		redacted := slices.Clone(values)
		for j, value := range values {
			redacted[j] = i.redactMDValue(key, value)
		}
		result[key] = redacted
	}
	return result
}

func (i *Interceptor) redactMDValue(key string, value string) string {
	switch key {
	case "authorization":
		return i.redactMDAuthorization(value)
	default:
		return value
	}
}

func (i *Interceptor) redactMDAuthorization(value string) string {
	position := strings.Index(value, " ")
	if position == -1 {
		return redactMark
	}
	scheme := value[0:position]
	return fmt.Sprintf("%s %s", scheme, redactMark)
}

// isCustomerNetworkMethod reports whether the method handles network data that
// must be omitted from diagnostic logs.
func isCustomerNetworkMethod(method string) bool {
	return strings.Contains(method, "/osac.public.v1.VirtualNetworks/") ||
		strings.Contains(method, "/osac.public.v1.Subnets/") ||
		strings.Contains(method, "/osac.public.v1.SecurityGroups/") ||
		strings.Contains(method, "/osac.public.v1.ExternalIPs/") ||
		strings.Contains(method, "/osac.public.v1.ExternalIPPools/") ||
		strings.Contains(method, "/osac.public.v1.ExternalIPAttachments/") ||
		strings.Contains(method, "/osac.private.v1.ExternalIPAttachments/") ||
		strings.Contains(method, "/osac.private.v1.ExternalIPs/") ||
		strings.Contains(method, "/osac.private.v1.ExternalIPPools/") ||
		strings.Contains(method, "/osac.private.v1.NATGateways/") ||
		strings.Contains(method, "/osac.private.v1.VirtualNetworks/") ||
		strings.Contains(method, "/osac.private.v1.Subnets/") ||
		strings.Contains(method, "/osac.private.v1.SecurityGroups/") ||
		strings.Contains(method, "/osac.public.v1.NATGateways/")
}

// messageLogFields returns log fields for a stream message: the serialized size (if debug is enabled) and the
// body dump (if bodies are enabled).
func (i *Interceptor) messageLogFields(ctx context.Context, logger *slog.Logger, message any) []any {
	var fields []any
	if message != nil && logger.Enabled(ctx, slog.LevelDebug) {
		if pm, ok := message.(proto.Message); ok {
			fields = append(fields, slog.Int("bytes", proto.Size(pm)))
		}
	}
	if i.bodies && message != nil {
		bodyField, ok := i.dumpMessage(ctx, "message", message)
		if ok {
			fields = append(fields, bodyField)
		}
	}
	return fields
}

// dumpMessage tries to covert the given message to something that can be added to the log and returns the corresponding
// log fields.
func (i *Interceptor) dumpMessage(ctx context.Context, key string, value any) (field any, ok bool) {
	switch message := value.(type) {
	case proto.Message:
		if i.redact {
			message = redactProtoMessage(message)
		}
		bytes, err := protojson.Marshal(message)
		if err != nil {
			i.logger.ErrorContext(
				ctx,
				"Failed to marshal protocol buffers message",
				slog.Any("error", err),
			)
			return
		}
		var data any
		err = json.Unmarshal(bytes, &data)
		if err != nil {
			i.logger.ErrorContext(
				ctx,
				"Failed to unmarshal protocol buffers message",
				slog.Any("error", err),
			)
			return
		}
		ok = true
		field = slog.Any(key, data)
	default:
		i.logger.ErrorContext(
			ctx,
			"Failed to dump value because it isn't a protocol buffers message",
			slog.String("type", fmt.Sprintf("%T", value)),
		)
	}
	return
}

const (
	publicSecretMessage  = protoreflect.FullName("osac.public.v1.Secret")
	privateSecretMessage = protoreflect.FullName("osac.private.v1.Secret")

	publicPermissionRuleMessage  = protoreflect.FullName("osac.public.v1.PermissionRule")
	privatePermissionRuleMessage = protoreflect.FullName("osac.private.v1.PermissionRule")

	publicComputeInstanceMessage      = protoreflect.FullName("osac.public.v1.ComputeInstance")
	privateComputeInstanceMessage     = protoreflect.FullName("osac.private.v1.ComputeInstance")
	publicMetadataMessage             = protoreflect.FullName("osac.public.v1.Metadata")
	privateMetadataMessage            = protoreflect.FullName("osac.private.v1.Metadata")
	publicComputeInstancesListRequest = protoreflect.FullName(
		"osac.public.v1.ComputeInstancesListRequest",
	)
	privateComputeInstancesListRequest = protoreflect.FullName(
		"osac.private.v1.ComputeInstancesListRequest",
	)

	publicComputeInstanceSpec        = protoreflect.FullName("osac.public.v1.ComputeInstanceSpec")
	privateComputeInstanceSpec       = protoreflect.FullName("osac.private.v1.ComputeInstanceSpec")
	publicComputeInstanceStatus      = protoreflect.FullName("osac.public.v1.ComputeInstanceStatus")
	privateComputeInstanceStatus     = protoreflect.FullName("osac.private.v1.ComputeInstanceStatus")
	publicComputeInstanceCatalogItem = protoreflect.FullName(
		"osac.public.v1.ComputeInstanceCatalogItem",
	)
	privateComputeInstanceCatalogItem = protoreflect.FullName(
		"osac.private.v1.ComputeInstanceCatalogItem",
	)
	publicComputeInstanceCatalogItemFields = protoreflect.FullName(
		"osac.public.v1.ComputeInstanceCatalogItemFields",
	)
	privateComputeInstanceCatalogItemFields = protoreflect.FullName(
		"osac.private.v1.ComputeInstanceCatalogItemFields",
	)
)

// redactProtoMessage returns a copy with Secret data, permission rule values,
// metadata, and sensitive ComputeInstance and catalog fields redacted.
// The copy ensures that logging never changes the message sent through gRPC.
func redactProtoMessage(message proto.Message) proto.Message {
	result := proto.Clone(message)
	redactProtoMessageFields(result.ProtoReflect(), false)
	return result
}

// redactProtoMessageFields redacts Secret payloads and sensitive instance and catalog data in place.
func redactProtoMessageFields(message protoreflect.Message, redactMetadata bool) {
	switch message.Descriptor().FullName() {
	case publicComputeInstanceMessage, privateComputeInstanceMessage,
		publicComputeInstanceCatalogItem, privateComputeInstanceCatalogItem:
		redactMetadata = true
	}

	fields := message.Descriptor().Fields()
	for index := 0; index < fields.Len(); index++ {
		field := fields.Get(index)
		if isSensitiveComputeInstancesListFilter(field) {
			if message.Has(field) {
				message.Set(field, protoreflect.ValueOfString(redactMark))
			}
			continue
		}
		if isSensitiveComputeInstanceField(field) {
			if field.Kind() == protoreflect.StringKind {
				message.Set(field, protoreflect.ValueOfString(redactMark))
			} else {
				message.Clear(field)
			}
			continue
		}
		if redactMetadata && isMetadata(message.Descriptor()) {
			switch field.Name() {
			case "creator":
				if message.Has(field) {
					message.Set(field, protoreflect.ValueOfString(redactMark))
				}
				continue
			case "annotations", "labels":
				message.Clear(field)
				continue
			}
		}
		if field.IsMap() {
			if field.Name() == "data" && isSecret(field.ContainingMessage()) {
				values := message.Mutable(field).Map()
				values.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool {
					values.Set(key, protoreflect.ValueOfBytes([]byte(redactMark)))
					return true
				})
				continue
			}
			if field.MapValue().Kind() == protoreflect.MessageKind || field.MapValue().Kind() == protoreflect.GroupKind {
				message.Get(field).Map().Range(func(_ protoreflect.MapKey, value protoreflect.Value) bool {
					redactProtoMessageFields(value.Message(), redactMetadata)
					return true
				})
			}
			continue
		}
		if field.IsList() {
			if field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind {
				list := message.Get(field).List()
				for index := 0; index < list.Len(); index++ {
					redactProtoMessageFields(list.Get(index).Message(), redactMetadata)
				}
				continue
			}
			if field.Kind() == protoreflect.StringKind && isPermissionRule(field.ContainingMessage()) {
				list := message.Mutable(field).List()
				for index := 0; index < list.Len(); index++ {
					list.Set(index, protoreflect.ValueOfString(redactMark))
				}
			}
			continue
		}
		if field.Kind() == protoreflect.StringKind && isPermissionRule(field.ContainingMessage()) {
			if message.Has(field) {
				message.Set(field, protoreflect.ValueOfString(redactMark))
			}
			continue
		}
		if (field.Kind() == protoreflect.MessageKind || field.Kind() == protoreflect.GroupKind) && message.Has(field) {
			redactProtoMessageFields(message.Get(field).Message(), redactMetadata)
		}
	}
}

// isMetadata reports whether the descriptor represents public or private metadata.
func isMetadata(message protoreflect.MessageDescriptor) bool {
	return message.FullName() == publicMetadataMessage || message.FullName() == privateMetadataMessage
}

// isSensitiveComputeInstancesListFilter identifies list filters that may expose customer data.
func isSensitiveComputeInstancesListFilter(field protoreflect.FieldDescriptor) bool {
	if field.Name() != "filter" {
		return false
	}
	switch field.ContainingMessage().FullName() {
	case publicComputeInstancesListRequest, privateComputeInstancesListRequest:
		return true
	}
	return false
}

// isSensitiveComputeInstanceField identifies ComputeInstance fields omitted from body logs.
func isSensitiveComputeInstanceField(field protoreflect.FieldDescriptor) bool {
	name := field.Name()
	switch field.ContainingMessage().FullName() {
	case publicComputeInstanceSpec, privateComputeInstanceSpec:
		switch name {
		case "template_parameters", "user_data_source", "ssh_key", "network_attachments":
			return true
		}
	case publicComputeInstanceStatus, privateComputeInstanceStatus:
		switch name {
		case "interfaces", "external_ip_address", "compute_network_attachment_statuses":
			return true
		}
	case publicComputeInstanceCatalogItem, privateComputeInstanceCatalogItem:
		return name == "description" || name == "template_parameters"
	case publicComputeInstanceCatalogItemFields, privateComputeInstanceCatalogItemFields:
		switch name {
		case "network_attachments", "ssh_key", "user_data_source":
			return true
		}
	}
	return false
}

func isSecret(message protoreflect.MessageDescriptor) bool {
	name := message.FullName()
	return name == publicSecretMessage || name == privateSecretMessage
}

func isPermissionRule(message protoreflect.MessageDescriptor) bool {
	name := message.FullName()
	return name == publicPermissionRuleMessage || name == privatePermissionRuleMessage
}

type interceptorServerStream struct {
	parent *Interceptor
	logger *slog.Logger
	stream grpc.ServerStream
}

func (s *interceptorServerStream) Context() context.Context {
	return s.stream.Context()
}

func (s *interceptorServerStream) SendMsg(message any) error {
	// Call the stream:
	err := s.stream.SendMsg(message)

	// Write the details of the sent message:
	ctx := s.stream.Context()
	messageFields := s.parent.messageLogFields(ctx, s.logger, message)
	if err != nil {
		messageFields = append(messageFields, slog.Any("error", err))
	}
	s.logger.DebugContext(ctx, "Sent stream message", messageFields...)

	return err
}

func (s *interceptorServerStream) RecvMsg(message any) error {
	// Return inmediately if this is the end of the stream:
	err := s.stream.RecvMsg(message)
	if errors.Is(err, io.EOF) {
		return err
	}

	// Write the details of the received message:
	ctx := s.stream.Context()
	messageFields := s.parent.messageLogFields(ctx, s.logger, message)
	if err != nil {
		messageFields = append(messageFields, slog.Any("error", err))
	}
	s.logger.DebugContext(ctx, "Received stream message", messageFields...)

	return err
}

func (s *interceptorServerStream) SendHeader(md metadata.MD) error {
	// Call the stream:
	err := s.stream.SendHeader(md)

	// Write the details of the sent header:
	ctx := s.stream.Context()
	var metadataFields []any
	if s.parent.headers {
		if s.parent.redact {
			md = s.parent.redactMD(md)
		}
		mdField := slog.Any("metadata", md)
		metadataFields = append(metadataFields, mdField)
	}
	if err != nil {
		errField := slog.Any("error", err)
		metadataFields = append(metadataFields, errField)
	}
	s.logger.DebugContext(ctx, "Sent stream header", metadataFields...)

	return err
}

func (s *interceptorServerStream) SetHeader(md metadata.MD) error {
	// Call the stream:
	err := s.stream.SetHeader(md)

	// Write the details of the set header:
	ctx := s.stream.Context()
	var metadataFields []any
	if s.parent.headers {
		if s.parent.redact {
			md = s.parent.redactMD(md)
		}
		mdField := slog.Any("metadata", md)
		metadataFields = append(metadataFields, mdField)
	}
	if err != nil {
		errField := slog.Any("error", err)
		metadataFields = append(metadataFields, errField)
	}
	s.logger.DebugContext(ctx, "Set stream header", metadataFields...)

	return err
}

func (s *interceptorServerStream) SetTrailer(md metadata.MD) {
	// Call the stream:
	s.stream.SetTrailer(md)

	// Write the details of the set header:
	ctx := s.stream.Context()
	var metadataFields []any
	if s.parent.headers {
		if s.parent.redact {
			md = s.parent.redactMD(md)
		}
		mdField := slog.Any("metadata", md)
		metadataFields = append(metadataFields, mdField)
	}
	s.logger.DebugContext(ctx, "Set stream trailer", metadataFields...)
}

type interceptorClientStream struct {
	parent *Interceptor
	logger *slog.Logger
	stream grpc.ClientStream
}

func (s *interceptorClientStream) Context() context.Context {
	return s.stream.Context()
}

func (s *interceptorClientStream) SendMsg(message any) error {
	// Call the stream:
	err := s.stream.SendMsg(message)

	// Write the details of the sent message:
	ctx := s.stream.Context()
	messageFields := s.parent.messageLogFields(ctx, s.logger, message)
	if err != nil {
		messageFields = append(messageFields, slog.Any("error", err))
	}
	s.logger.DebugContext(ctx, "Sent stream message", messageFields...)

	return err
}

func (s *interceptorClientStream) RecvMsg(message any) error {
	// Call the stream:
	err := s.stream.RecvMsg(message)

	// Check if this is the end of the stream:
	if errors.Is(err, io.EOF) {
		return err
	}

	// Write the details of the received message:
	ctx := s.stream.Context()
	messageFields := s.parent.messageLogFields(ctx, s.logger, message)
	if err != nil {
		messageFields = append(messageFields, slog.Any("error", err))
	}
	s.logger.DebugContext(ctx, "Received stream message", messageFields...)

	return err
}

func (s *interceptorClientStream) Header() (metadata.MD, error) {
	// Call the stream:
	md, err := s.stream.Header()

	// Write the details of the received header:
	ctx := s.stream.Context()
	var metadataFields []any
	if s.parent.headers {
		if s.parent.redact {
			md = s.parent.redactMD(md)
		}
		mdField := slog.Any("metadata", md)
		metadataFields = append(metadataFields, mdField)
	}
	if err != nil {
		errField := slog.Any("error", err)
		metadataFields = append(metadataFields, errField)
	}
	s.logger.DebugContext(ctx, "Received stream header", metadataFields...)

	return md, err
}

func (s *interceptorClientStream) Trailer() metadata.MD {
	// Call the stream:
	md := s.stream.Trailer()

	// Write the details of the received trailer:
	ctx := s.stream.Context()
	var metadataFields []any
	if s.parent.headers {
		if s.parent.redact {
			md = s.parent.redactMD(md)
		}
		mdField := slog.Any("metadata", md)
		metadataFields = append(metadataFields, mdField)
	}
	s.logger.DebugContext(ctx, "Received stream trailer", metadataFields...)

	return md
}

func (s *interceptorClientStream) CloseSend() error {
	// Call the stream:
	err := s.stream.CloseSend()

	// Write the details of the close send:
	ctx := s.stream.Context()
	var closeFields []any
	if err != nil {
		errField := slog.Any("error", err)
		closeFields = append(closeFields, errField)
	}
	s.logger.DebugContext(ctx, "Closed send side of stream", closeFields...)

	return err
}
