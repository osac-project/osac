/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package grpcserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	itesting "github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("PostgreSQL human RPC permissions", func() {
	const tenant = "authz-tenant"
	const foreign = "authz-other"
	const tenantUserRoleID = "019dd9f6-36cf-77bc-8041-c6a6a415c185"
	const platformRoleID = "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"

	var (
		client    *grpc.ClientConn
		observer  *pgx.Conn
		newCaller func(jwt.MapClaims) context.Context
	)

	BeforeEach(func() {
		db, err := dbContainer.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)
		observer, err = db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(observer.Close, ctx)
		for _, name := range []string{tenant, foreign} {
			_, err := observer.Exec(ctx, `insert into tenants (id, name, tenant, data) values ($1, $1, $1, '{}')`, name)
			Expect(err).ToNot(HaveOccurred())
		}
		manager, err := database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).ToNot(HaveOccurred())
		tx, err := database.NewTxInterceptor().SetLogger(logger).SetManager(manager).Build()
		Expect(err).ToNot(HaveOccurred())
		tenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
		Expect(err).ToNot(HaveOccurred())
		evaluator, err := auth.NewEvaluator().
			AddEmergencyServiceAccounts([]string{"emergency"}).
			SetAAPSecretReaderIssuer("https://issuer.example.test").
			SetManagedServiceAccountResolver(serviceaccounts.ResolveAuthorization).
			SetHumanRolePermissions(dao.GrantStore{}.LoadHumanRolePermissions, permissionCatalog).Build()
		Expect(err).ToNot(HaveOccurred())
		projects, err := dao.NewMetadataFetcher().SetLogger(logger).SetTable("projects").Build()
		Expect(err).ToNot(HaveOccurred())
		authz, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).
			SetMetadataFetcher(projects).SetStreamTxManager(manager).Build()
		Expect(err).ToNot(HaveOccurred())

		// Supply Keycloak-shaped claims through the real authentication interceptor.
		validator := auth.NewMockJwtValidator(ctrl)
		tokens := make(map[string]*jwt.Token)
		validator.EXPECT().Validate(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, raw string) (*jwt.Token, error) {
				if token := tokens[raw]; token != nil {
					return token, nil
				}
				return nil, fmt.Errorf("unknown fixture token")
			}).AnyTimes()
		newCaller = func(claims jwt.MapClaims) context.Context {
			token := itesting.MakeTokenObject(nil, claims)
			tokens[token.Raw] = token
			return metadata.NewOutgoingContext(ctx, metadata.Pairs(auth.Authorization, "Bearer "+token.Raw))
		}
		authn, err := auth.NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).Build()
		Expect(err).ToNot(HaveOccurred())

		server := itesting.NewServer(
			grpc.ChainUnaryInterceptor(tx.UnaryServer, authn.UnaryServer, authz.UnaryServer),
			grpc.ChainStreamInterceptor(authn.StreamServer, authz.StreamServer),
		)
		DeferCleanup(server.Stop)
		registry := prometheus.NewRegistry()
		users, err := servers.NewPrivateUsersServer().SetLogger(logger).SetTenancyLogic(tenancy).
			SetAttributionLogic(attribution).SetMetricsRegisterer(registry).Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = RegisterResourceServers(ctx, server.Registrar(), ResourceServerDeps{
			Logger: logger, TenancyLogic: tenancy, MetricsRegisterer: registry, HubScheme: hubScheme,
			PrivateAttributionLogic: attribution, PublicAttributionLogic: attribution,
			TierResolver: tierResolver, SecretStore: vault.NewMockSecretStore(ctrl),
			PrivateUsersServer: users, PermissionCatalog: permissionCatalog,
			Services:           &services.Flags{CaaS: true, VMaaS: true, BMaaS: true, MaaS: true},
			NetworkingSettings: servers.DefaultNetworkingSettings(),
		})
		Expect(err).ToNot(HaveOccurred())
		reviews, err := servers.NewSelfSubjectAccessReviewsServer().
			SetLogger(logger).SetEvaluator(evaluator).SetTenancyLogic(tenancy).Build()
		Expect(err).ToNot(HaveOccurred())
		publicv1.RegisterSelfSubjectAccessReviewsServer(server.Registrar(), reviews)
		publicv1.RegisterEventsServer(server.Registrar(), watchTransactionProbe{acquired: func() int32 {
			return pool.Stat().AcquiredConns()
		}})
		server.Start()
		client, err = grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(client.Close)
	})

	caller := func(role string) context.Context {
		return newCaller(jwt.MapClaims{
			"username": "test-user", "organization": []any{tenant},
			"realm_access": map[string]any{"roles": []any{role}},
		})
	}

	review := func(caller context.Context, path, targetTenant, projectName string) bool {
		GinkgoHelper()
		service, method, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		target := publicv1.Metadata_builder{Tenant: targetTenant, Name: projectName}.Build()
		if service == publicv1.ProjectMemberships_ServiceDesc.ServiceName {
			target.SetProject(projectName)
		}
		response, err := publicv1.NewSelfSubjectAccessReviewsClient(client).Create(caller,
			publicv1.SelfSubjectAccessReviewsCreateRequest_builder{
				Object: publicv1.SelfSubjectAccessReview_builder{
					Metadata: target,
					Spec:     publicv1.SelfSubjectAccessReviewSpec_builder{Service: service, Method: method}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		return response.GetObject().GetStatus().GetAllowed()
	}

	It("applies committed edits and deletion to a live RPC and its review using the same JWT", func() {
		user := caller("")
		admin := newCaller(jwt.MapClaims{"username": "platform-admin", "groups": []any{"admins"}})
		roles := publicv1.NewRolesClient(client)
		seeded, err := roles.Get(admin, publicv1.RolesGetRequest_builder{Id: tenantUserRoleID}.Build())
		Expect(err).ToNot(HaveOccurred())
		builtin := seeded.GetObject()
		original := builtin.GetSpec().GetPermissions()
		withoutList := make([]*publicv1.PermissionRule, 0, len(original))
		for _, rule := range original {
			if rule.GetService() != "osac.public.roles" {
				withoutList = append(withoutList, rule)
			}
		}
		check := func(want bool) {
			GinkgoHelper()
			_, err := roles.List(user, &publicv1.RolesListRequest{})
			if want {
				Expect(err).ToNot(HaveOccurred())
			} else {
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			}
			Expect(review(user, publicv1.Roles_List_FullMethodName, tenant, "")).To(Equal(want))
		}
		edit := func(permissions []*publicv1.PermissionRule) {
			GinkgoHelper()
			builtin.GetSpec().SetPermissions(permissions)
			result, err := roles.Update(admin, publicv1.RolesUpdateRequest_builder{
				Object: builtin, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.permissions"}},
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			builtin = result.GetObject()
		}
		check(true)
		edit(withoutList)
		check(false)
		edit(original)
		check(true)

		_, err = observer.Exec(ctx, `update roles set
			data = jsonb_set(data, '{spec,permissions}', '"invalid-rules"') where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		_, err = roles.List(user, &publicv1.RolesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.Internal))

		_, err = observer.Exec(ctx, `update roles set deletion_timestamp = now() where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		_, err = roles.List(user, &publicv1.RolesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		// A missing built-in Role cannot be replaced by a same-named Role.
		_, err = observer.Exec(ctx, `delete from roles where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		_, err = observer.Exec(ctx, `insert into roles (id, name, tenant, data)
			values ('replacement', 'tenant-user', 'shared',
			'{"spec":{"permissions":[{"service":"*","methods":["*"]}]}}')`)
		Expect(err).ToNot(HaveOccurred())
		_, err = roles.List(user, &publicv1.RolesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	It("ends authorization before entering the Events Watch handler", func() {
		user := caller("")
		watch := func() error {
			stream, err := publicv1.NewEventsClient(client).Watch(user, &publicv1.EventsWatchRequest{})
			Expect(err).ToNot(HaveOccurred())
			_, err = stream.Recv()
			return err
		}
		Expect(watch()).To(Succeed())
		_, err := observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}', '[]')
			where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		Expect(status.Code(watch())).To(Equal(codes.PermissionDenied))
	})

	It("applies seeded quota and reader permissions", func() {
		for _, role := range []string{"", "tenant-reader", "tenant-idp-manager", "tenant-admin", "cloud-provider-reader"} {
			Expect(review(caller(role), publicv1.QuotaUsage_Get_FullMethodName, tenant, "")).To(BeTrue(), role)
		}
		Expect(review(caller("tenant-admin"), publicv1.QuotaLimits_Create_FullMethodName, tenant, "")).To(BeTrue())
		Expect(review(caller("tenant-admin"), publicv1.QuotaDefaultLimits_Update_FullMethodName, tenant, "")).To(BeFalse())
		Expect(review(caller("cloud-provider-reader"), publicv1.QuotaDefaultLimits_List_FullMethodName, tenant, "")).To(BeTrue())
		defaults := publicv1.NewQuotaDefaultLimitsClient(client)
		_, err := defaults.List(caller("cloud-provider-reader"), &publicv1.QuotaDefaultLimitsListRequest{})
		Expect(err).ToNot(HaveOccurred())
		_, err = defaults.List(caller("tenant-reader"), &publicv1.QuotaDefaultLimitsListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		for _, role := range []string{"tenant-reader", "cloud-provider-reader"} {
			reader := caller(role)
			Expect(review(reader, publicv1.Roles_Create_FullMethodName, tenant, "")).To(BeFalse())
			_, err := publicv1.NewRolesClient(client).Create(reader, publicv1.RolesCreateRequest_builder{
				Object: publicv1.Role_builder{
					Metadata: publicv1.Metadata_builder{Tenant: tenant, Name: "denied"}.Build(),
					Spec:     publicv1.RoleSpec_builder{Title: "Denied"}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		}
	})

	It("scopes tenant-admin Role CRUD and delegation", func() {
		admin := caller("tenant-admin")
		roles := publicv1.NewRolesClient(client)
		permission := publicv1.PermissionRule_builder{Service: "osac.public.roles", Methods: []string{"get"}}.Build()
		create := func(target string, rule *publicv1.PermissionRule) (*publicv1.Role, error) {
			response, err := roles.Create(admin, publicv1.RolesCreateRequest_builder{Object: publicv1.Role_builder{
				Metadata: publicv1.Metadata_builder{Tenant: target, Name: "test-role"}.Build(),
				Spec:     publicv1.RoleSpec_builder{Title: "Test role", Permissions: []*publicv1.PermissionRule{rule}}.Build(),
			}.Build()}.Build())
			return response.GetObject(), err
		}
		_, err := create(foreign, permission)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = create(auth.SharedTenant, permission)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = create(tenant, publicv1.PermissionRule_builder{Service: "osac.private.*", Methods: []string{"*"}}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		role, err := create(tenant, permission)
		Expect(err).ToNot(HaveOccurred())
		_, err = roles.Get(admin, publicv1.RolesGetRequest_builder{Id: role.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		role.GetSpec().SetTitle("Updated")
		_, err = roles.Update(admin, publicv1.RolesUpdateRequest_builder{
			Object: role, UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
		}.Build())
		Expect(err).ToNot(HaveOccurred())

		shared, err := roles.Get(admin, publicv1.RolesGetRequest_builder{Id: tenantUserRoleID}.Build())
		Expect(err).ToNot(HaveOccurred())
		shared.GetObject().GetSpec().SetTitle("Forbidden")
		_, err = roles.Update(admin, publicv1.RolesUpdateRequest_builder{
			Object: shared.GetObject(), UpdateMask: &fieldmaskpb.FieldMask{Paths: []string{"spec.title"}},
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = roles.Delete(admin, publicv1.RolesDeleteRequest_builder{Id: tenantUserRoleID}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		bindings := publicv1.NewRoleBindingsClient(client)
		_, err = bindings.Create(admin, publicv1.RoleBindingsCreateRequest_builder{
			Object: publicv1.RoleBinding_builder{
				Metadata: publicv1.Metadata_builder{Tenant: tenant, Name: "local-binding"}.Build(),
				Spec: publicv1.RoleBindingSpec_builder{
					Role:  publicv1.RoleReference_builder{Id: role.GetId()}.Build(),
					Users: []*publicv1.UserReference{publicv1.UserReference_builder{Id: "user-id"}.Build()},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(status.Convert(err).Message()).To(ContainSubstring("tenant-defined Role"))

		_, err = roles.Delete(admin, publicv1.RolesDeleteRequest_builder{Id: role.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Shrinking the provider role's rules must never make its Keycloak assignment delegable.
		_, err = observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}', '[]')
			where id = $1`, platformRoleID)
		Expect(err).ToNot(HaveOccurred())
		_, err = bindings.Create(admin, publicv1.RoleBindingsCreateRequest_builder{
			Object: publicv1.RoleBinding_builder{
				Metadata: publicv1.Metadata_builder{Tenant: tenant, Name: "platform-binding"}.Build(),
				Spec: publicv1.RoleBindingSpec_builder{
					Role: publicv1.RoleReference_builder{Id: platformRoleID, Tenant: "shared"}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	It("preserves independent project-group grants and requires membership for non-admins", func() {
		_, err := observer.Exec(ctx, `insert into projects (id, name, tenant, project, data) values ('team-id', 'team', $1, '', '{}')`, tenant)
		Expect(err).ToNot(HaveOccurred())

		projects := publicv1.NewProjectsClient(client)
		request := publicv1.ProjectsGetRequest_builder{Id: "team-id"}.Build()
		_, err = projects.Get(caller(""), request)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = projects.Get(caller("tenant-admin"), request)
		Expect(err).ToNot(HaveOccurred())
		_, err = observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}',
			'[{"service":"osac.public.selfsubjectaccessreviews","methods":["create"]}]')
			where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		member := func(group string) context.Context {
			return newCaller(jwt.MapClaims{
				"username": "team-" + group, "organization": map[string]any{
					tenant: map[string]any{"groups": []any{"/team/system:" + group}},
				},
			})
		}
		_, err = projects.Get(member("viewers"), request)
		Expect(err).ToNot(HaveOccurred())
		Expect(review(member("viewers"), publicv1.Projects_Update_FullMethodName, tenant, "team")).To(BeFalse())
		Expect(review(member("managers"), publicv1.Projects_Update_FullMethodName, tenant, "team")).To(BeTrue())
		Expect(review(member("managers"), publicv1.Projects_Update_FullMethodName, foreign, "team")).To(BeFalse())
		manager := newCaller(jwt.MapClaims{
			"username": "manager-in-one-tenant",
			"organization": map[string]any{
				tenant:  map[string]any{"groups": []any{"/team/system:managers"}},
				foreign: map[string]any{"groups": []any{}},
			},
		})
		Expect(review(manager, publicv1.ProjectMemberships_Create_FullMethodName, tenant, "team")).To(BeTrue())
		Expect(review(manager, publicv1.ProjectMemberships_Create_FullMethodName, foreign, "team")).To(BeFalse())
	})
})

type watchTransactionProbe struct {
	publicv1.UnimplementedEventsServer
	acquired func() int32
}

func (s watchTransactionProbe) Watch(_ *publicv1.EventsWatchRequest, stream grpc.ServerStreamingServer[publicv1.EventsWatchResponse]) error {
	if _, err := database.TxFromContext(stream.Context()); err == nil || s.acquired() != 0 {
		return status.Error(codes.Internal, "authorization still holds a PostgreSQL transaction")
	}
	return stream.Send(&publicv1.EventsWatchResponse{})
}
