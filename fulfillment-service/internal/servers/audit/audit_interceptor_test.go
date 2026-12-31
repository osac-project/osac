/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0
*/

package audit

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/IBM/sarama"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/kafka"
	"github.com/osac-project/osac/fulfillment-service/internal/requestid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

type recordingPublisher struct {
	records []*privatev1.AuditRecord
}

type testSubjectResolver struct {
	subject *auth.Subject
}

func (r testSubjectResolver) ResolveSubject(context.Context, *auth.AuthContext, string) (*auth.Subject, error) {
	return r.subject, nil
}

type testServerStream struct {
	ctx context.Context
}

func (s *testServerStream) SetHeader(metadata.MD) error  { return nil }
func (s *testServerStream) SendHeader(metadata.MD) error { return nil }
func (s *testServerStream) SetTrailer(metadata.MD)       {}
func (s *testServerStream) Context() context.Context     { return s.ctx }
func (s *testServerStream) SendMsg(any) error            { return nil }
func (s *testServerStream) RecvMsg(any) error            { return io.EOF }

func (p *recordingPublisher) Enqueue(record *privatev1.AuditRecord) bool {
	p.records = append(p.records, proto.Clone(record).(*privatev1.AuditRecord))
	return true
}

func (p *recordingPublisher) Close() error {
	return nil
}

func TestResponseTargetProjectionUsesMatchingFullReference(t *testing.T) {
	record := &privatev1.AuditRecord{}
	response := &publicv1.ClusterTemplatesGetResponse{
		Object: &publicv1.ClusterTemplate{
			Id: "cluster-123",
			Metadata: &publicv1.Metadata{
				Name:   "cluster-name",
				Tenant: "tenant-a",
			},
		},
	}

	setTargetFromResponseObject(record, response)

	require.Equal(t, "cluster-123", record.GetClusterTemplate().GetId())
	require.Equal(t, "cluster-name", record.GetClusterTemplate().GetName())
	require.Equal(t, "tenant-a", record.GetClusterTemplate().GetTenant())
}

func TestResponseTargetProjectionSkipsLocalReferenceVariants(t *testing.T) {
	record := &privatev1.AuditRecord{}
	response := &publicv1.ClustersGetResponse{
		Object: &publicv1.Cluster{Id: "cluster-123"},
	}

	setTargetFromResponseObject(record, response)

	require.Nil(t, record.GetTargetObject())
}

func TestResponseTargetProjectionSkipsUnknownObject(t *testing.T) {
	record := &privatev1.AuditRecord{}
	response := &publicv1.CapabilitiesGetResponse{}

	setTargetFromResponseObject(record, response)

	require.Nil(t, record.GetTargetObject())
}

func TestResponseTargetProjectionCopiesFullReferenceFromResponseObject(t *testing.T) {
	record := &privatev1.AuditRecord{}
	response := &publicv1.ClusterVersionsGetResponse{
		Object: &publicv1.ClusterVersion{
			Id: "version-7",
			Metadata: &publicv1.Metadata{
				Name:   "stable",
				Tenant: "tenant-a",
			},
		},
	}

	setTargetFromResponseObject(record, response)

	require.True(t, proto.Equal(&privatev1.ClusterVersionReference{
		Id:     "version-7",
		Name:   "stable",
		Tenant: "tenant-a",
	}, record.GetClusterVersion()))
}

func TestResponseTargetProjectionSkipsAbsentObject(t *testing.T) {
	record := &privatev1.AuditRecord{}
	response := &publicv1.ClusterTemplatesGetResponse{}

	setTargetFromResponseObject(record, response)

	require.Nil(t, record.GetTargetObject())
}

func TestCopyMatchingReferenceFieldsOnlyCopiesCompatibleFields(t *testing.T) {
	resource := &privatev1.Cluster{
		Id: "cluster-123",
		Metadata: &privatev1.Metadata{
			Name:   "cluster-name",
			Tenant: "tenant-a",
		},
	}
	target := &privatev1.ClusterLocalReference{}

	copyMatchingReferenceFields(resource.ProtoReflect(), target.ProtoReflect())

	require.Equal(t, "cluster-123", target.GetId())
	require.Equal(t, "cluster-name", target.GetName())
	require.Nil(t, target.ProtoReflect().Descriptor().Fields().ByName("tenant"))
}

func TestReferenceTypeNameUsesFullResourceName(t *testing.T) {
	got := referenceTypeName((&privatev1.Cluster{}).ProtoReflect().Descriptor())
	require.Equal(t, protoreflect.FullName("osac.private.v1.ClusterReference"), got)
}

func TestMethodSelection(t *testing.T) {
	for _, test := range []struct {
		method string
		status codes.Code
		want   bool
	}{
		{method: "/osac.public.v1.Clusters/Get", status: codes.OK, want: false},
		{method: "/osac.public.v1.Clusters/Get", status: codes.PermissionDenied, want: true},
		{method: "/osac.public.v1.Secrets/Get", status: codes.OK, want: true},
		{method: "/osac.public.v1.AuditRecords/List", status: codes.OK, want: true},
		{method: "/osac.private.v1.Secrets/Get", status: codes.OK, want: true},
		{method: "/osac.private.v1.Secrets/List", status: codes.OK, want: true},
		{method: "/osac.private.v1.Clusters/Get", status: codes.OK, want: false},
		{method: "/grpc.health.v1.Health/Check", status: codes.OK, want: false},
		{method: "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", status: codes.OK, want: false},
	} {
		t.Run(test.method+"/"+test.status.String(), func(t *testing.T) {
			require.Equal(t, test.want, shouldCaptureResponse(test.method, test.status))
		})
	}
}

func TestBuildRecordUsesVerifiedSubjectOnly(t *testing.T) {
	subject := &auth.Subject{
		User:    "alice",
		Tenant:  "tenant-a",
		Tenants: collections.NewSet("tenant-a"),
	}
	ctx := auth.ContextWithSubject(requestid.NewContext(context.Background()), subject)
	now := timestamppb.Now()
	record := buildRecord(ctx, "/osac.public.v1.ClusterTemplates/Get", codes.OK.String(), now, false)

	require.Equal(t, "tenant-a", record.GetMetadata().GetTenant())
	require.NotNil(t, record.GetActor().GetUser())
	require.Equal(t, "alice", record.GetActor().GetUser().GetName())
	require.Equal(t, "/osac.public.v1.ClusterTemplates/Get", record.GetAction())
	require.Equal(t, codes.OK.String(), record.GetOutcome())
	require.NotEmpty(t, record.GetId())
	require.Equal(t, record.GetId(), record.GetMetadata().GetName())
	require.True(t, now.AsTime().Equal(record.GetEventTimestamp().AsTime()))
}

func TestBuildRecordFallsBackToSystemWithoutVerifiedTenant(t *testing.T) {
	record := buildRecord(requestid.NewContext(context.Background()), "/service/method", codes.Unauthenticated.String(), timestamppb.Now(), false)

	require.Equal(t, "system", record.GetMetadata().GetTenant())
	require.Nil(t, record.GetActor())
}

func TestAuditActorDoesNotInferServiceAccountFromUsername(t *testing.T) {
	subject := &auth.Subject{User: "service-account-alice", Tenant: "tenant-a"}
	actor := auditActor(subject)
	require.NotNil(t, actor.GetUser())
	require.Nil(t, actor.GetServiceAccount())
}

func TestAuditActorRecordsManagedServiceAccount(t *testing.T) {
	subject := &auth.Subject{User: "client-id", Tenant: "tenant-a", ManagedServiceAccount: true}
	actor := auditActor(subject)
	require.NotNil(t, actor.GetServiceAccount())
	require.Equal(t, "client-id", actor.GetServiceAccount().GetId())
	require.Equal(t, "client-id", actor.GetServiceAccount().GetName())
	require.Equal(t, "tenant-a", actor.GetServiceAccount().GetTenant())
	require.Empty(t, actor.GetServiceAccount().GetProject())
	require.Nil(t, actor.GetUser())
}

func TestUnaryInterceptorPublishesRequestAndResponseRecords(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	request := &publicv1.ClusterTemplatesCreateRequest{Object: &publicv1.ClusterTemplate{Id: "request-target"}}
	info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.ClusterTemplates/Create"}
	response := &publicv1.ClusterTemplatesCreateResponse{Object: &publicv1.ClusterTemplate{
		Id: "cluster-template",
		Metadata: &publicv1.Metadata{
			Name:   "template-a",
			Tenant: "tenant-a",
		},
	}}

	ctx := auth.ContextWithSubject(requestid.NewContext(context.Background()), subject)
	got, err := interceptor.UnaryServer(ctx, request, info, func(handlerCtx context.Context, req any) (any, error) {
		require.Equal(t, requestid.FromContext(ctx), requestid.FromContext(handlerCtx))
		return response, nil
	})

	require.NoError(t, err)
	require.Same(t, response, got)
	require.Len(t, publisher.records, 2)
	require.Equal(t, "PENDING", publisher.records[0].GetOutcome())
	require.Equal(t, codes.OK.String(), publisher.records[1].GetOutcome())
	require.NotEmpty(t, requestid.FromContext(ctx))
	require.Equal(t, requestid.FromContext(ctx), publisher.records[0].GetRequestId())
	require.Equal(t, publisher.records[0].GetRequestId(), publisher.records[1].GetRequestId())
	require.NotEqual(t, publisher.records[0].GetId(), publisher.records[1].GetId())
	require.Nil(t, publisher.records[0].GetTargetObject())
	require.Equal(t, "cluster-template", publisher.records[1].GetClusterTemplate().GetId())
	require.NotContains(t, publisher.records[0].String(), "request-target")
}

func TestUnaryInterceptorReadsSubjectFromIncomingContext(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName}

	_, err := interceptor.UnaryServer(auth.ContextWithSubject(requestid.NewContext(context.Background()), subject),
		&publicv1.ClustersCreateRequest{}, info, func(context.Context, any) (any, error) {
			return &publicv1.ClustersCreateResponse{}, nil
		})

	require.NoError(t, err)
	require.Len(t, publisher.records, 2)
	for _, record := range publisher.records {
		require.Equal(t, subject.Tenant, record.GetMetadata().GetTenant())
		require.Equal(t, subject.User, record.GetActor().GetUser().GetName())
	}
}

func TestUnaryInterceptorDoesNotPublishResponseWithoutAuthenticatedSubject(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Get_FullMethodName}

	_, err := interceptor.UnaryServer(context.Background(), &publicv1.ClustersCreateRequest{}, info,
		func(context.Context, any) (any, error) {
			return &publicv1.ClustersGetResponse{}, nil
		})

	require.NoError(t, err)
	require.Empty(t, publisher.records)
}

func TestUnaryInterceptorPublishesDeniedGETAfterStatusIsKnown(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Get_FullMethodName}

	_, err := interceptor.UnaryServer(auth.ContextWithSubject(requestid.NewContext(context.Background()), subject), &publicv1.ClustersGetRequest{}, info,
		func(ctx context.Context, _ any) (any, error) {
			return nil, status.Error(codes.PermissionDenied, "denied")
		})

	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Len(t, publisher.records, 2)
	require.Equal(t, requestOutcomePending, publisher.records[0].GetOutcome())
	require.Equal(t, codes.PermissionDenied.String(), publisher.records[1].GetOutcome())
	require.Equal(t, "tenant-a", publisher.records[0].GetMetadata().GetTenant())
}

func TestAuditAndAuthzInterceptorsComposeForAllowedAndDeniedCalls(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(map[bool]string{true: "allowed", false: "denied"}[allowed], func(t *testing.T) {
			publisher := &recordingPublisher{}
			auditInterceptor, err := NewInterceptor().SetPublisher(publisher).Build()
			require.NoError(t, err)

			evaluator := auth.NewMockAuthorizationEvaluator(gomock.NewController(t))
			caller := &auth.Subject{
				User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a"),
			}
			token := &jwt.Token{Claims: jwt.MapClaims{
				"preferred_username": caller.User,
				"organization":       []any{caller.Tenant},
			}}
			validator := auth.NewMockJwtValidator(gomock.NewController(t))
			authnInterceptor, err := auth.NewGrpcAuthnInterceptor().
				SetLogger(slog.Default()).
				SetJwtValidator(validator).
				SetSubjectResolver(testSubjectResolver{subject: caller}).
				Build()
			require.NoError(t, err)
			validator.EXPECT().Validate(gomock.Any(), "audit-test-token").Return(token, nil)
			evaluator.EXPECT().Evaluate(gomock.Any(), gomock.Any(), publicv1.Clusters_Create_FullMethodName).
				DoAndReturn(func(ctx context.Context, _ *auth.AuthContext, _ string) (*auth.AuthzDecision, error) {
					require.Equal(t, caller.User, auth.SubjectFromContext(ctx).User)
					return &auth.AuthzDecision{Allowed: allowed, SubjectUser: "alice", SubjectTenant: "tenant-a"}, nil
				})
			authzInterceptor, err := auth.NewGrpcAuthzInterceptor().
				SetLogger(slog.Default()).
				SetEvaluator(evaluator).
				Build()
			require.NoError(t, err)
			ctx := metadata.NewIncomingContext(requestid.NewContext(context.Background()),
				metadata.Pairs(auth.Authorization, "Bearer audit-test-token"))
			info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName}
			_, err = authnInterceptor.UnaryServer(ctx, &publicv1.ClustersCreateRequest{}, info,
				func(ctx context.Context, req any) (any, error) {
					return auditInterceptor.UnaryServer(ctx, req, info, func(ctx context.Context, req any) (any, error) {
						return authzInterceptor.UnaryServer(ctx, req, info, func(context.Context, any) (any, error) {
							return &publicv1.ClustersCreateResponse{}, nil
						})
					})
				})

			if allowed {
				require.NoError(t, err)
			} else {
				require.Equal(t, codes.PermissionDenied, status.Code(err))
			}
			require.Len(t, publisher.records, 2)
			require.Equal(t, "PENDING", publisher.records[0].GetOutcome())
			if allowed {
				require.Equal(t, codes.OK.String(), publisher.records[1].GetOutcome())
			} else {
				require.Equal(t, codes.PermissionDenied.String(), publisher.records[1].GetOutcome())
			}
			for _, record := range publisher.records {
				require.Equal(t, "tenant-a", record.GetMetadata().GetTenant())
				require.NotNil(t, record.GetActor())
				require.Equal(t, "alice", record.GetActor().GetUser().GetName())
			}
		})
	}
}

func TestAuditUsesAuthnResolvedSubjectInProductionInterceptorOrder(t *testing.T) {
	publisher := &recordingPublisher{}
	auditInterceptor, err := NewInterceptor().SetPublisher(publisher).Build()
	require.NoError(t, err)
	caller := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	token := &jwt.Token{Claims: jwt.MapClaims{
		"preferred_username": caller.User,
		"organization":       []any{caller.Tenant},
	}}
	validator := auth.NewMockJwtValidator(gomock.NewController(t))
	validator.EXPECT().Validate(gomock.Any(), "audit-test-token").Return(token, nil)
	authnInterceptor, err := auth.NewGrpcAuthnInterceptor().
		SetLogger(slog.Default()).
		SetJwtValidator(validator).
		SetSubjectResolver(testSubjectResolver{subject: caller}).
		Build()
	require.NoError(t, err)
	evaluator := auth.NewMockAuthorizationEvaluator(gomock.NewController(t))
	evaluator.EXPECT().Evaluate(gomock.Any(), gomock.Any(), publicv1.Clusters_Create_FullMethodName).
		Return(&auth.AuthzDecision{
			Allowed: true, SubjectUser: caller.User, SubjectTenant: caller.Tenant,
			SubjectTenants: []string{caller.Tenant},
		}, nil)
	authzInterceptor, err := auth.NewGrpcAuthzInterceptor().
		SetLogger(slog.Default()).
		SetEvaluator(evaluator).
		Build()
	require.NoError(t, err)
	ctx := metadata.NewIncomingContext(requestid.NewContext(context.Background()),
		metadata.Pairs(auth.Authorization, "Bearer audit-test-token"))
	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName}

	_, err = authnInterceptor.UnaryServer(ctx, &publicv1.ClustersCreateRequest{}, info,
		func(ctx context.Context, request any) (any, error) {
			return auditInterceptor.UnaryServer(ctx, request, info,
				func(ctx context.Context, request any) (any, error) {
					return authzInterceptor.UnaryServer(ctx, request, info,
						func(ctx context.Context, _ any) (any, error) {
							authorized, ok := auth.SubjectFromContextOK(ctx)
							require.True(t, ok)
							require.Equal(t, caller.User, authorized.User)
							require.Equal(t, caller.Tenant, authorized.Tenant)
							return &publicv1.ClustersCreateResponse{}, nil
						})
				})
		})

	require.NoError(t, err)
	require.Len(t, publisher.records, 2)
	require.Equal(t, publisher.records[0].GetRequestId(), publisher.records[1].GetRequestId())
	for _, record := range publisher.records {
		require.Equal(t, caller.Tenant, record.GetMetadata().GetTenant())
		require.Equal(t, caller.User, record.GetActor().GetUser().GetName())
	}
}

func TestAuditInterceptorRecordsUnauthenticatedCallWithoutActor(t *testing.T) {
	publisher := &recordingPublisher{}
	auditInterceptor, err := NewInterceptor().SetPublisher(publisher).Build()
	require.NoError(t, err)

	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName}
	validator := auth.NewMockJwtValidator(gomock.NewController(t))
	validator.EXPECT().Validate(gomock.Any(), "invalid-token").Return(nil, errors.New("invalid token"))
	authnInterceptor, err := auth.NewGrpcAuthnInterceptor().SetLogger(slog.Default()).SetJwtValidator(validator).Build()
	require.NoError(t, err)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(auth.Authorization, "Bearer invalid-token"))
	_, err = authnInterceptor.UnaryServer(ctx, &publicv1.ClustersCreateRequest{}, info,
		func(ctx context.Context, req any) (any, error) {
			return auditInterceptor.UnaryServer(ctx, req, info,
				func(context.Context, any) (any, error) {
					return &publicv1.ClustersCreateResponse{}, nil
				})
		})

	require.Equal(t, codes.Unauthenticated, status.Code(err))
	require.Empty(t, publisher.records)
}

func TestAuditInterceptorRecordsAnonymousSubjectFromContext(t *testing.T) {
	publisher := &recordingPublisher{}
	auditInterceptor, err := NewInterceptor().SetPublisher(publisher).Build()
	require.NoError(t, err)
	authnInterceptor, err := auth.NewGrpcAuthnInterceptor().
		SetLogger(slog.Default()).
		SetJwtValidator(auth.NewMockJwtValidator(gomock.NewController(t))).
		AddAnonymousMethodRegex("^" + publicv1.Clusters_Create_FullMethodName + "$").
		SetSubjectResolver(testSubjectResolver{subject: auth.Guest}).
		Build()
	require.NoError(t, err)
	info := &grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName}

	_, err = authnInterceptor.UnaryServer(requestid.NewContext(context.Background()), nil, info,
		func(ctx context.Context, request any) (any, error) {
			return auditInterceptor.UnaryServer(ctx, request, info, func(context.Context, any) (any, error) {
				return nil, nil
			})
		})

	require.NoError(t, err)
	require.Len(t, publisher.records, 2)
	require.Equal(t, requestOutcomePending, publisher.records[0].GetOutcome())
	require.Equal(t, publisher.records[0].GetRequestId(), publisher.records[1].GetRequestId())
	for _, record := range publisher.records {
		require.Equal(t, "system", record.GetMetadata().GetTenant())
		require.Equal(t, "guest", record.GetActor().GetUser().GetName())
	}
}

func TestAuditAndAuthzInterceptorsComposeForDeniedStream(t *testing.T) {
	publisher := &recordingPublisher{}
	auditInterceptor, err := NewInterceptor().SetPublisher(publisher).Build()
	require.NoError(t, err)
	caller := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	evaluator := auth.NewMockAuthorizationEvaluator(gomock.NewController(t))
	evaluator.EXPECT().Evaluate(gomock.Any(), gomock.Any(), publicv1.Events_Watch_FullMethodName).
		DoAndReturn(func(ctx context.Context, _ *auth.AuthContext, _ string) (*auth.AuthzDecision, error) {
			require.Equal(t, "alice", auth.SubjectFromContext(ctx).User)
			return &auth.AuthzDecision{Allowed: false, SubjectUser: "alice", SubjectTenant: "tenant-a"}, nil
		})
	authzInterceptor, err := auth.NewGrpcAuthzInterceptor().
		SetLogger(slog.Default()).
		SetEvaluator(evaluator).
		Build()
	require.NoError(t, err)

	token := &jwt.Token{Claims: jwt.MapClaims{
		"preferred_username": "alice",
		"organization":       []any{"tenant-a"},
	}}
	validator := auth.NewMockJwtValidator(gomock.NewController(t))
	validator.EXPECT().Validate(gomock.Any(), "audit-test-token").Return(token, nil)
	authnInterceptor, err := auth.NewGrpcAuthnInterceptor().
		SetLogger(slog.Default()).
		SetJwtValidator(validator).
		SetSubjectResolver(testSubjectResolver{subject: caller}).
		Build()
	require.NoError(t, err)
	ctx := metadata.NewIncomingContext(requestid.NewContext(context.Background()),
		metadata.Pairs(auth.Authorization, "Bearer audit-test-token"))
	info := &grpc.StreamServerInfo{FullMethod: publicv1.Events_Watch_FullMethodName}
	stream := &testServerStream{ctx: ctx}
	err = authnInterceptor.StreamServer(nil, stream, info, func(server any, stream grpc.ServerStream) error {
		return auditInterceptor.StreamServer(server, stream, info,
			func(server any, stream grpc.ServerStream) error {
				return authzInterceptor.StreamServer(server, stream, info,
					func(any, grpc.ServerStream) error { return nil })
			})
	})

	require.Equal(t, codes.PermissionDenied, status.Code(err))
	require.Len(t, publisher.records, 2)
	for _, record := range publisher.records {
		require.Equal(t, "tenant-a", record.GetMetadata().GetTenant())
		require.Equal(t, "alice", record.GetActor().GetUser().GetName())
	}
}

func TestStreamInterceptorReadsSubjectFromIncomingContext(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a"}
	ctx := auth.ContextWithSubject(requestid.NewContext(context.Background()), subject)
	stream := &testServerStream{ctx: ctx}
	info := &grpc.StreamServerInfo{FullMethod: "/custom.Service/Watch"}

	err := interceptor.StreamServer(nil, stream, info, func(any, grpc.ServerStream) error {
		return nil
	})

	require.NoError(t, err)
	require.Len(t, publisher.records, 2)
	for _, record := range publisher.records {
		require.Equal(t, subject.Tenant, record.GetMetadata().GetTenant())
		require.Equal(t, subject.User, record.GetActor().GetUser().GetName())
		require.NotEmpty(t, record.GetRequestId())
		require.Equal(t, requestid.FromContext(ctx), record.GetRequestId())
	}
}

func TestAuditAttributionPreservesPlatformAdministratorHomeTenant(t *testing.T) {
	subject := &auth.Subject{
		User:           "admin",
		Tenant:         auth.SystemTenant,
		PlatformScoped: true,
		HomeTenant:     "admin-home",
	}

	tenant, actor := auditAttribution(subject)

	require.Equal(t, "admin-home", tenant)
	require.Equal(t, "admin-home", actor.GetUser().GetTenant())
	require.Equal(t, auth.SystemTenant, auditTenant(&auth.Subject{
		Tenant: auth.SystemTenant, PlatformScoped: true,
	}))
	require.Equal(t, systemTenant, auditTenant(&auth.Subject{PlatformScoped: true}))
}

func TestAuditPublisherPublishesToTenantTopic(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	broker, err := kafka.NewContainer().SetLogger(logger).Build()
	require.NoError(t, err)
	require.NoError(t, broker.Start(ctx))
	defer func() { require.NoError(t, broker.Stop(context.Background())) }()
	config, err := broker.Config()
	require.NoError(t, err)
	admin, err := sarama.NewClusterAdmin([]string{broker.Brokers()}, config)
	require.NoError(t, err)
	retention := "-1"
	err = admin.CreateTopic(testAuditTopicPrefix+"tenant-publish", &sarama.TopicDetail{
		NumPartitions:     1,
		ReplicationFactor: 1,
		ConfigEntries:     map[string]*string{"retention.ms": &retention},
	}, false)
	if err != nil {
		require.ErrorIs(t, err, sarama.ErrTopicAlreadyExists)
	}
	require.NoError(t, admin.Close())
	settleClient, err := sarama.NewClient([]string{broker.Brokers()}, config)
	require.NoError(t, err)
	require.NoError(t, settleClient.RefreshMetadata(testAuditTopicPrefix+"tenant-publish"))
	_, err = settleClient.Leader(testAuditTopicPrefix+"tenant-publish", 0)
	require.NoError(t, err)
	require.NoError(t, settleClient.Close())
	publisherConfig := *config
	publisherConfig.Admin.Timeout = 5 * time.Second
	publisherConfig.Producer.Return.Successes = true
	producer, err := sarama.NewSyncProducer([]string{broker.Brokers()}, &publisherConfig)
	require.NoError(t, err)
	defer func() { require.NoError(t, producer.Close()) }()
	contextProducer, ok := producer.(sarama.SyncProducerContext)
	require.True(t, ok)
	publisherAdmin, err := sarama.NewClusterAdmin([]string{broker.Brokers()}, &publisherConfig)
	require.NoError(t, err)
	defer func() { require.NoError(t, publisherAdmin.Close()) }()
	publisher, err := NewPublisher().
		SetLogger(logger).
		SetProducer(contextProducer).
		SetAdmin(publisherAdmin).
		SetTopicPrefix(testAuditTopicPrefix).
		SetQueueCapacity(4).
		SetRetryCount(1).
		SetRetryDelay(10 * time.Millisecond).
		SetRetryCap(20 * time.Millisecond).
		SetDrainTimeout(5 * time.Second).
		Build()
	require.NoError(t, err)
	client, err := sarama.NewClient([]string{broker.Brokers()}, config)
	require.NoError(t, err)
	defer func() { require.NoError(t, client.Close()) }()
	consumer, err := sarama.NewConsumerFromClient(client)
	require.NoError(t, err)
	defer func() { require.NoError(t, consumer.Close()) }()
	topic := testAuditTopicPrefix + "tenant-publish"
	var partition sarama.PartitionConsumer
	require.Eventually(t, func() bool {
		_ = client.RefreshMetadata(topic)
		var consumeErr error
		partition, consumeErr = consumer.ConsumePartition(topic, 0, sarama.OffsetOldest)
		return consumeErr == nil
	}, 15*time.Second, 100*time.Millisecond)
	defer func() { require.NoError(t, partition.Close()) }()
	record := buildRecordWithAttribution(
		"request-id", "/osac.public.v1.Clusters/Create", "OK", time.Now(), "tenant-publish",
		nil,
	)
	require.True(t, publisher.Enqueue(record))
	require.NoError(t, publisher.Close())
	eventually := time.NewTimer(5 * time.Second)
	defer eventually.Stop()
	select {
	case message := <-partition.Messages():
		var decoded privatev1.AuditRecord
		require.NoError(t, proto.Unmarshal(message.Value, &decoded))
		require.True(t, proto.Equal(record, &decoded))
		require.Equal(t, record.GetId(), string(message.Key))
	case <-eventually.C:
		t.Fatal("timed out waiting for audit record in Kafka")
	}
}

func TestUnaryInterceptorPublishesFailureResponseWithoutTarget(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/Create"}
	wantErr := status.Error(codes.PermissionDenied, "sensitive detail")

	_, err := interceptor.UnaryServer(auth.ContextWithSubject(requestid.NewContext(context.Background()), subject), &publicv1.ClustersCreateRequest{},
		info, func(ctx context.Context, _ any) (any, error) {
			return nil, wantErr
		})

	require.ErrorIs(t, err, wantErr)
	require.Len(t, publisher.records, 2)
	require.Nil(t, publisher.records[1].GetTargetObject())
	require.NotContains(t, publisher.records[1].String(), "sensitive detail")
}

func TestUnaryInterceptorDoesNotCaptureUnselectedGET(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/Get"}

	_, err := interceptor.UnaryServer(context.Background(), &publicv1.ClustersGetRequest{}, info,
		func(context.Context, any) (any, error) {
			return &publicv1.ClustersGetResponse{Object: &publicv1.Cluster{}}, nil
		})

	require.NoError(t, err)
	require.Empty(t, publisher.records)
}

func TestDescriptorPolicyUsesHTTPMappingAndExclusions(t *testing.T) {
	descriptor, err := protoregistry.GlobalFiles.FindDescriptorByName("osac.public.v1.Clusters.Get")
	require.NoError(t, err)
	method, ok := descriptor.(protoreflect.MethodDescriptor)
	require.True(t, ok)
	httpMethod, mapped := httpMapping(method)
	require.True(t, mapped)
	require.Equal(t, http.MethodGet, httpMethod)
	require.True(t, isExcludedMethod("/grpc.health.v1.Health/Check"))
	require.True(t, isExcludedMethod("/grpc.reflection.v1.ServerReflection/ServerReflectionInfo"))
}

func TestUnaryInterceptorKeepsUnknownForPlainError(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/Create"}

	_, err := interceptor.UnaryServer(auth.ContextWithSubject(requestid.NewContext(context.Background()), subject), &publicv1.ClustersCreateRequest{}, info,
		func(ctx context.Context, _ any) (any, error) {
			return nil, errors.New("storage lookup failed")
		})

	require.Error(t, err)
	require.Len(t, publisher.records, 2)
	require.Equal(t, "tenant-a", publisher.records[0].GetMetadata().GetTenant())
	require.Equal(t, codes.Unknown.String(), publisher.records[1].GetOutcome())
	require.NotContains(t, publisher.records[1].String(), "storage lookup failed")
}

func TestUnaryInterceptorKeepsUnknownStatusForPlainError(t *testing.T) {
	publisher := &recordingPublisher{}
	interceptor := &Interceptor{publisher: publisher}
	subject := &auth.Subject{User: "alice", Tenant: "tenant-a", Tenants: collections.NewSet("tenant-a")}
	info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/Create"}

	_, err := interceptor.UnaryServer(auth.ContextWithSubject(requestid.NewContext(context.Background()), subject), &publicv1.ClustersCreateRequest{}, info,
		func(ctx context.Context, _ any) (any, error) {
			return nil, errors.New("storage lookup failed")
		})

	require.Error(t, err)
	require.Len(t, publisher.records, 2)
	require.Equal(t, "tenant-a", publisher.records[0].GetMetadata().GetTenant())
	require.Equal(t, codes.Unknown.String(), publisher.records[1].GetOutcome())
	require.NotContains(t, publisher.records[1].String(), "storage lookup failed")
}
