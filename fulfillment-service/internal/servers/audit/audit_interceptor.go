/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package audit

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/timestamppb"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const (
	requestOutcomePending = "PENDING"
	systemTenant          = "system"
)

var sensitiveGETMethods = map[string]struct{}{
	"/osac.public.v1.Secrets/Get":       {},
	"/osac.public.v1.Secrets/List":      {},
	"/osac.private.v1.Secrets/Get":      {},
	"/osac.private.v1.Secrets/List":     {},
	"/osac.public.v1.AuditRecords/List": {},
}

var excludedMethodPrefixes = []string{
	"/grpc.health.v1.Health/",
	"/grpc.reflection.v1.ServerReflection/",
	"/grpc.reflection.v1alpha.ServerReflection/",
}

type Publisher interface {
	Enqueue(*privatev1.AuditRecord) bool
	Close() error
}

type Interceptor struct {
	publisher Publisher
}

type InterceptorBuilder struct {
	publisher Publisher
}

func NewInterceptor() *InterceptorBuilder {
	return &InterceptorBuilder{}
}

func (b *InterceptorBuilder) SetPublisher(value Publisher) *InterceptorBuilder {
	b.publisher = value
	return b
}

func (b *InterceptorBuilder) Build() (*Interceptor, error) {
	if b.publisher == nil {
		return nil, fmt.Errorf("publisher is mandatory")
	}
	return &Interceptor{publisher: b.publisher}, nil
}

type onBehalfKey struct{}

// OnBehalfUnaryServer is installed only on the dedicated listener after authentication.
// Its RPC method names are identical to ordinary workload operations. Never infer delegation
// from a client-supplied header or from the service account's name.
func (i *Interceptor) OnBehalfUnaryServer(ctx context.Context, request any,
	info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	details := &privatev1.AuditOnBehalf{}
	if token := auth.TokenFromContext(ctx); token != nil && token.Valid {
		if claims, err := auth.ExtractAuthContext(token); err == nil {
			details.SetIssuer(claims.Issuer)
			details.SetSubject(claims.TokenSubject)
			details.SetUsername(claims.Username)
		}
	}
	return i.UnaryServer(context.WithValue(ctx, onBehalfKey{}, details), request, info, handler)
}

// SetOnBehalfTarget adds verified scope to the completion only. Called synchronously
// after resolving the live use grant, before checking the account's workload permission.
func SetOnBehalfTarget(ctx context.Context, tenant, accountID string) {
	if details, ok := ctx.Value(onBehalfKey{}).(*privatev1.AuditOnBehalf); ok {
		details.SetTargetTenant(tenant)
		details.SetEffectiveAccountId(accountID)
	}
}

func (i *Interceptor) UnaryServer(ctx context.Context, request any,
	info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (response any, err error) {
	finish := i.beginRequest(ctx, info.FullMethod)
	defer func() {
		finish(err, func(record *privatev1.AuditRecord) {
			if err == nil {
				setTargetFromResponseObject(record, response)
			}
		})
	}()
	response, err = handler(ctx, request)
	return response, err
}

func (i *Interceptor) StreamServer(server any, stream grpc.ServerStream,
	info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	finish := i.beginRequest(stream.Context(), info.FullMethod)
	defer func() {
		finish(err, nil)
	}()
	err = handler(server, stream)
	return err
}

func (i *Interceptor) beginRequest(ctx context.Context, method string) func(
	error, func(*privatev1.AuditRecord),
) {
	requestID := uuid.New()
	received := time.Now()
	details, delegated := ctx.Value(onBehalfKey{}).(*privatev1.AuditOnBehalf)
	subject, ok := auth.SubjectFromContextOK(ctx)
	// Keep the owning tenant from authentication, not the selected tenant.
	// Snapshot each phase independently: only the response may know the target.
	record := func(outcome string, at time.Time) *privatev1.AuditRecord {
		tenant, actor := auditAttribution(subject)
		if delegated {
			actor = privatev1.AuditActor_builder{OnBehalf: proto.CloneOf(details)}.Build()
		}
		return buildRecordWithAttribution(requestID, method, outcome, at, tenant, actor)
	}
	capture := delegated || shouldCaptureMethod(method)
	if ok && capture {
		i.enqueue(record(requestOutcomePending, received))
	}
	return func(err error, augmentResponse func(*privatev1.AuditRecord)) {
		code := status.Code(err)
		if !ok || (!capture && !shouldCaptureResponse(method, code)) {
			return
		}
		if !capture {
			i.enqueue(record(requestOutcomePending, received))
		}
		response := record(code.String(), time.Now())
		if augmentResponse != nil {
			augmentResponse(response)
		}
		i.enqueue(response)
	}
}

func shouldCaptureMethod(method string) bool {
	for _, prefix := range excludedMethodPrefixes {
		if strings.HasPrefix(method, prefix) {
			return false
		}
	}
	if _, ok := sensitiveGETMethods[method]; ok {
		return true
	}
	verb, mapped := methodHTTPVerb(method)
	return !mapped || verb != http.MethodGet
}

func shouldCaptureResponse(method string, code codes.Code) bool {
	if shouldCaptureMethod(method) {
		return true
	}
	verb, mapped := methodHTTPVerb(method)
	return mapped && verb == http.MethodGet &&
		(code == codes.Unauthenticated || code == codes.PermissionDenied)
}

func methodHTTPVerb(method string) (string, bool) {
	serviceName, methodName, ok := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	if !ok {
		return "", false
	}
	desc, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(serviceName))
	if err != nil {
		return "", false
	}
	service, ok := desc.(protoreflect.ServiceDescriptor)
	if !ok {
		return "", false
	}
	methodDesc := service.Methods().ByName(protoreflect.Name(methodName))
	if methodDesc == nil {
		return "", false
	}
	return httpMapping(methodDesc)
}

func httpMapping(method protoreflect.MethodDescriptor) (string, bool) {
	if method == nil || method.Options() == nil {
		return "", false
	}
	rule, ok := proto.GetExtension(method.Options(), annotations.E_Http).(*annotations.HttpRule)
	if !ok || rule == nil {
		return "", false
	}
	switch rule.GetPattern().(type) {
	case *annotations.HttpRule_Get:
		return http.MethodGet, true
	case *annotations.HttpRule_Post:
		return http.MethodPost, true
	case *annotations.HttpRule_Put:
		return http.MethodPut, true
	case *annotations.HttpRule_Patch:
		return http.MethodPatch, true
	case *annotations.HttpRule_Delete:
		return http.MethodDelete, true
	default:
		return "", false
	}
}

func isExcludedMethod(method string) bool {
	for _, prefix := range excludedMethodPrefixes {
		if strings.HasPrefix(method, prefix) {
			return true
		}
	}
	return false
}

func buildRecord(ctx context.Context, method, outcome string, eventTime *timestamppb.Timestamp,
	requestEvent bool) *privatev1.AuditRecord {
	subject, _ := auth.SubjectFromContextOK(ctx)
	if requestEvent {
		outcome = requestOutcomePending
	}
	tenant, actor := auditAttribution(subject)
	return buildRecordWithAttribution(uuid.New(), method, outcome, eventTime.AsTime(),
		tenant, actor)
}

func buildRecordWithAttribution(requestID, method, outcome string, eventTime time.Time, owner string,
	actor *privatev1.AuditActor) *privatev1.AuditRecord {
	id := uuid.New()
	record := &privatev1.AuditRecord{}
	record.SetId(id)
	record.SetMetadata(&privatev1.Metadata{Name: id, Tenant: owner})
	record.SetRequestId(requestID)
	record.SetEventTimestamp(timestamppb.New(eventTime))
	record.SetSource(privatev1.AuditSource_AUDIT_SOURCE_API)
	record.SetAction(method)
	record.SetOutcome(outcome)
	if actor != nil {
		record.SetActor(actor)
	}
	return record
}

func auditTenant(subject *auth.Subject) string {
	if subject != nil && subject.PlatformScoped && subject.HomeTenant != "" {
		return subject.HomeTenant
	}
	if subject != nil && subject.Tenant != "" {
		return subject.Tenant
	}
	return systemTenant
}

func auditAttribution(subject *auth.Subject) (string, *privatev1.AuditActor) {
	return auditTenant(subject), auditActor(subject)
}

func auditActor(subject *auth.Subject) *privatev1.AuditActor {
	if subject == nil || subject.User == "" {
		return nil
	}
	tenant := subject.Tenant
	if subject.PlatformScoped && subject.HomeTenant != "" {
		tenant = subject.HomeTenant
	}
	if subject.ManagedServiceAccount {
		return &privatev1.AuditActor{Subject: &privatev1.AuditActor_ServiceAccount{
			ServiceAccount: &privatev1.ServiceAccountReference{
				Id:     subject.User,
				Name:   subject.User,
				Tenant: tenant,
			},
		}}
	}
	return &privatev1.AuditActor{Subject: &privatev1.AuditActor_User{
		User: &privatev1.UserReference{Name: subject.User, Tenant: tenant},
	}}
}

func (i *Interceptor) enqueue(record *privatev1.AuditRecord) {
	if !i.publisher.Enqueue(record) {
		slog.Default().Warn("audit record dropped", slog.String("reason", "queue_full"))
	}
}

func setTargetFromResponseObject(record *privatev1.AuditRecord, response any) {
	responseMessage, ok := response.(interface{ ProtoReflect() protoreflect.Message })
	if !ok {
		return
	}

	responseReflect := responseMessage.ProtoReflect()
	objectField := responseReflect.Descriptor().Fields().ByName("object")
	if objectField == nil || objectField.Kind() != protoreflect.MessageKind {
		return
	}

	objectValue := responseReflect.Get(objectField)
	if !objectValue.IsValid() || !objectValue.Message().IsValid() {
		return
	}
	resource := objectValue.Message()

	targetOneof := record.ProtoReflect().Descriptor().Oneofs().ByName("target_object")
	if targetOneof == nil {
		return
	}

	targetType := referenceTypeName(resource.Descriptor())
	if targetType == "" {
		return
	}

	targetDescriptor, err := protoregistry.GlobalFiles.FindDescriptorByName(targetType)
	if err != nil {
		return
	}
	targetMessageDescriptor, ok := targetDescriptor.(protoreflect.MessageDescriptor)
	if !ok {
		return
	}

	var targetField protoreflect.FieldDescriptor
	for i := 0; i < targetOneof.Fields().Len(); i++ {
		field := targetOneof.Fields().Get(i)
		if field.Message().Name() != targetMessageDescriptor.Name() {
			continue
		}
		if strings.HasSuffix(string(field.Message().Name()), "LocalReference") {
			return
		}
		targetField = field
		break
	}
	if targetField == nil {
		return
	}

	target, err := protoregistry.GlobalTypes.FindMessageByName(targetField.Message().FullName())
	if err != nil {
		return
	}
	targetMessage := target.New()
	copyMatchingReferenceFields(resource, targetMessage)
	record.ProtoReflect().Set(targetField, protoreflect.ValueOfMessage(targetMessage))
}

func referenceTypeName(resource protoreflect.MessageDescriptor) protoreflect.FullName {
	name := string(resource.Name()) + "Reference"
	return resource.FullName().Parent().Append(protoreflect.Name(name))
}

func copyMatchingReferenceFields(resource, target protoreflect.Message) {
	targetFields := target.Descriptor().Fields()
	for i := 0; i < targetFields.Len(); i++ {
		targetField := targetFields.Get(i)
		var sourceValue protoreflect.Value
		var sourceField protoreflect.FieldDescriptor
		if targetField.Name() == "name" || targetField.Name() == "tenant" {
			if metadata := resource.Descriptor().Fields().ByName("metadata"); metadata != nil &&
				metadata.Kind() == protoreflect.MessageKind && resource.Has(metadata) {
				sourceField = metadata.Message().Fields().ByName(targetField.Name())
				if sourceField != nil {
					sourceValue = resource.Get(metadata).Message().Get(sourceField)
				}
			}
		}
		if sourceField == nil {
			sourceField = resource.Descriptor().Fields().ByName(targetField.Name())
			if sourceField == nil {
				continue
			}
			sourceValue = resource.Get(sourceField)
		}
		if !compatibleFieldKinds(sourceField, targetField) {
			continue
		}
		target.Set(targetField, sourceValue)
	}
}

func compatibleFieldKinds(source, target protoreflect.FieldDescriptor) bool {
	return source.Kind() == target.Kind() && source.Cardinality() == target.Cardinality()
}
