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
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	reflectionv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	itesting "github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("PostgreSQL RPC permissions", func() {
	const tenant = "authz-tenant"
	const foreign = "authz-other"
	const broker = "https://issuer.example.test"
	const tenantUserRoleID = "019dd9f6-36cf-77bc-8041-c6a6a415c185"
	const tenantAdminRoleID = "019dd9f6-36cd-78bf-9fa2-1be4464108b0"
	const tenantIDPManagerRoleID = "019dd9f6-d573-beaa-41c5-96965e594cc6"
	const providerIDPManagerRoleID = "019dd9f6-36d0-7a1a-8e9b-4c7d2f6a1b03"
	const automationRoleID = "cd33ed2b-5a5f-4b0a-adcb-5a0a567fa511"
	const reflectionRoleID = "2122939f-a586-499b-bf3d-90f9f10eeb57"
	const platformRoleID = "019dd9f6-36cb-7824-ac1c-6455d8a7a9b5"

	var (
		client      *grpc.ClientConn
		observer    *pgx.Conn
		newCaller   func(jwt.MapClaims) context.Context
		secretStore *vault.MockSecretStore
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
			SetAAPSecretReaderIssuer(broker).
			SetUserRoleBindings(broker, database.LoadUserRoleBindings).
			SetManagedServiceAccountResolver(serviceaccounts.ResolveAuthorization).
			SetRolePermissions(database.LoadRolePermissions, permissionCatalog).Build()
		Expect(err).ToNot(HaveOccurred())
		projects, err := dao.NewMetadataFetcher().SetLogger(logger).SetTable("projects").Build()
		Expect(err).ToNot(HaveOccurred())
		memberships, err := dao.NewMetadataFetcher().SetLogger(logger).SetTable("project_memberships").Build()
		Expect(err).ToNot(HaveOccurred())
		authz, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).
			SetMetadataFetcher(projects).SetProjectMembershipMetadataFetcher(memberships).SetStreamTxManager(manager).Build()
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
			token := itesting.MakeTokenObject(nil, maps.Clone(claims))
			tokens[token.Raw] = token
			return metadata.NewOutgoingContext(ctx, metadata.Pairs(auth.Authorization, "Bearer "+token.Raw))
		}
		authn, err := auth.NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).
			SetSubjectResolver(evaluator).SetStreamTxManager(manager).AddAnonymousMethodRegex(anonymousMethodsRegex).Build()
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
		secretStore = vault.NewMockSecretStore(ctrl)
		_, err = RegisterResourceServers(ctx, server.Registrar(), ResourceServerDeps{
			Logger: logger, TenancyLogic: tenancy, AuthorizationEvaluator: evaluator,
			MetricsRegisterer: registry, HubScheme: hubScheme,
			PrivateAttributionLogic: attribution, PublicAttributionLogic: attribution,
			TierResolver: tierResolver, SecretStore: secretStore,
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
		grpcServer := server.Registrar().(*grpc.Server)
		reflectionv1.RegisterServerReflectionServer(grpcServer, reflectionTransactionProbe{
			ServerReflectionServer: reflection.NewServerV1(reflection.ServerOptions{Services: grpcServer}),
			acquired:               func() int32 { return pool.Stat().AcquiredConns() },
		})
		capabilities, err := servers.NewPrivateCapabilitiesServer().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		privatev1.RegisterCapabilitiesServer(grpcServer, capabilities)
		publicCapabilities, err := servers.NewCapabilitiesServer().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		publicv1.RegisterCapabilitiesServer(grpcServer, publicCapabilities)

		server.Start()
		client, err = grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(client.Close)
	})

	storeUser := func(username, tenantName, subject string) string {
		GinkgoHelper()
		id := tenantName + "-" + username
		_, err := observer.Exec(ctx, `insert into users (id, name, tenant, data)
			values ($1, $1, $2, jsonb_build_object(
				'spec', jsonb_build_object('username', $3::text, 'enabled', true),
				'status', jsonb_build_object('keycloak_user_id', $4::text)))
			on conflict (id) do nothing`, id, tenantName, username, subject)
		Expect(err).NotTo(HaveOccurred())
		return id
	}

	storeBinding := func(id, tenantName, userID, roleName string) {
		GinkgoHelper()
		tag, err := observer.Exec(ctx, `insert into role_bindings (id, name, tenant, data)
			select $1, $1, $2, jsonb_build_object('spec', jsonb_build_object('role', jsonb_build_object('id', id),
				'users', jsonb_build_array(jsonb_build_object('id', $3::text))))
			from roles where name = $4 on conflict (id) do update set deletion_timestamp = 'epoch'`,
			id, tenantName, userID, roleName)
		Expect(err).NotTo(HaveOccurred())
		Expect(tag.RowsAffected()).To(Equal(int64(1)))
	}

	caller := func(role string) context.Context {
		if role == "osac-csi-driver" {
			return newCaller(jwt.MapClaims{"preferred_username": "service-account-osac-csi-driver", "azp": role,
				"realm_access": map[string]any{"roles": []any{role}}})
		}
		tenantName := tenant
		switch role {
		case auth.CloudProviderAdminRole, auth.CloudProviderIDPManagerRole, auth.CloudProviderReaderRole:
			tenantName = auth.SystemTenant
		}
		username := "test-user"
		if role != "" {
			username += "-" + role
			user := storeUser(username, tenantName, username)
			storeBinding(username+"-binding", tenantName, user, role)
		}
		return newCaller(jwt.MapClaims{
			"username": username, "organization": []any{tenantName}, "iss": broker, "sub": username,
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

	DescribeTable("persists the caller's home identity on a platform-scoped write",
		func(kind string) {
			claims := jwt.MapClaims{
				"preferred_username": "operator", "iss": broker, "sub": "operator",
				"organization": []any{tenant},
			}
			var expected string
			switch kind {
			case "user":
				homeUser := storeUser("operator", tenant, "operator")
				systemUser := storeUser("operator", auth.SystemTenant, "operator")
				storeBinding("platform-binding", auth.SystemTenant, systemUser, auth.CloudProviderAdminRole)
				expected = fmt.Sprintf(`{"user":{"id":%q,"name":%q,"tenant":%q}}`, homeUser, homeUser, tenant)
			case "client":
				claims["preferred_username"] = "service-account-osac-controller"
				claims["azp"] = "osac-controller"
				expected = fmt.Sprintf(`{"service_account":{"name":"service-account-osac-controller","tenant":%q}}`, tenant)
			case "kubernetes":
				namespace := "osac"
				if contents, err := os.ReadFile(k8sfiles.ServiceAccountNamespace); err == nil && strings.TrimSpace(string(contents)) != "" {
					namespace = strings.TrimSpace(string(contents))
				}
				claims = jwt.MapClaims{
					"sub": "system:serviceaccount:" + namespace + ":emergency", "kubernetes.io": map[string]any{},
				}
				expected = fmt.Sprintf(`{"service_account":{"name":"emergency","tenant":%q}}`, namespace)
			}
			response, err := publicv1.NewProjectsClient(client).Create(newCaller(claims),
				publicv1.ProjectsCreateRequest_builder{Object: publicv1.Project_builder{
					Metadata: publicv1.Metadata_builder{Name: "attributed", Tenant: foreign}.Build(),
					Spec:     publicv1.ProjectSpec_builder{Title: "Attributed"}.Build(),
				}.Build()}.Build())
			Expect(err).NotTo(HaveOccurred())
			var actor []byte
			Expect(observer.QueryRow(ctx, `select actor from changes
				where "table" = 'projects' and op = 'INSERT' and data->>'id' = $1`,
				response.GetObject().GetId()).Scan(&actor)).To(Succeed())
			Expect(actor).To(MatchJSON(expected))
		},
		Entry("platform User retains its home User instead of the system User", "user"),
		Entry("controller retains its service-account name and home tenant", "client"),
		Entry("emergency account retains its Kubernetes namespace", "kubernetes"),
	)

	It("applies committed edits and deletion to a live RPC and its review using the same JWT", func() {
		user := caller("")
		admin := caller(auth.CloudProviderAdminRole)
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

	It("revokes a deleted Role in live RPCs and reviews even after a same-named replacement", func() {
		const username = "reader-and-idp-manager"
		user := storeUser(username, tenant, username)
		storeBinding("reader-binding", tenant, user, "tenant-reader")
		storeBinding("idp-manager-binding", tenant, user, "tenant-idp-manager")
		reader := newCaller(jwt.MapClaims{"preferred_username": username, "organization": []any{tenant},
			"iss": broker, "sub": username})

		check := func(want bool) {
			GinkgoHelper()
			_, err := publicv1.NewUsersClient(client).List(reader, &publicv1.UsersListRequest{})
			if want {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			}
			Expect(review(reader, publicv1.Users_List_FullMethodName, tenant, "")).To(Equal(want))
		}
		check(true)
		_, err := observer.Exec(ctx, `delete from roles where id = $1`, tenantIDPManagerRoleID)
		Expect(err).NotTo(HaveOccurred())
		check(false)
		_, err = observer.Exec(ctx, `insert into roles (id, name, tenant, data)
    values ('replacement-idp-manager', 'tenant-idp-manager', 'shared',
      '{"spec":{"permissions":[{"service":"*","methods":["*"]}]}}')`)
		Expect(err).NotTo(HaveOccurred())
		check(false)
	})

	It("suppresses the baseline until the last live binding is removed", func() {
		userID := storeUser("bound-user", tenant, "broker-user")
		token := newCaller(jwt.MapClaims{"iss": broker, "sub": "broker-user", "username": "bound-user", "organization": []any{tenant}})
		list := func() codes.Code {
			_, err := publicv1.NewRolesClient(client).List(token, &publicv1.RolesListRequest{})
			return status.Code(err)
		}
		Expect(list()).To(Equal(codes.OK))
		_, err := observer.Exec(ctx, `insert into roles (id, name, tenant, data)
			values ('empty', 'empty', $1, '{"spec":{"permissions":[]}}')`, tenant)
		Expect(err).NotTo(HaveOccurred())
		storeBinding("empty-binding", tenant, userID, "empty")
		Expect(list()).To(Equal(codes.PermissionDenied))
		_, err = observer.Exec(ctx, "update roles set deletion_timestamp = now() where id = 'empty'")
		Expect(err).NotTo(HaveOccurred())
		Expect(list()).To(Equal(codes.PermissionDenied))
		_, err = observer.Exec(ctx, "update role_bindings set deletion_timestamp = now() where id = 'empty-binding'")
		Expect(err).NotTo(HaveOccurred())
		Expect(list()).To(Equal(codes.OK))
	})

	It("scopes live User RoleBindings by tenant, issuer and subject using one token", func() {
		const username = "multi-tenant-user"
		user := storeUser(username, tenant, "keycloak-subject")
		foreignUser := storeUser(username, foreign, "keycloak-subject")
		storeBinding("foreign-reader", foreign, foreignUser, "tenant-reader")
		claims := jwt.MapClaims{"iss": broker, "sub": "keycloak-subject", "preferred_username": username,
			"groups": []any{"admins"}, "organization": map[string]any{
				tenant:  map[string]any{"groups": []any{}},
				foreign: map[string]any{"groups": []any{"/other/system:managers"}},
			},
			"realm_access": map[string]any{"roles": []any{"tenant-admin", "cloud-provider-admin"}}}
		token := newCaller(claims)
		users := publicv1.NewUsersClient(client)
		_, err := users.List(token, &publicv1.UsersListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		storeBinding("admin-binding", tenant, user, "tenant-admin")
		response, err := users.List(token, &publicv1.UsersListRequest{})
		Expect(err).NotTo(HaveOccurred())
		Expect(response.GetItems()).To(HaveLen(1))
		Expect(response.GetItems()[0].GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(review(token, publicv1.Users_List_FullMethodName, tenant, "")).To(BeTrue())
		Expect(review(token, publicv1.Users_List_FullMethodName, foreign, "")).To(BeFalse())
		Expect(review(token, publicv1.RoleBindings_Create_FullMethodName, tenant, "")).To(BeTrue())
		Expect(review(token, publicv1.RoleBindings_Create_FullMethodName, foreign, "")).To(BeFalse())

		_, err = observer.Exec(ctx, `insert into secrets (id, name, tenant, data) values
			('protected-one', 'one', $1, '{"type":"SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL"}'),
			('protected-two', 'two', $2, '{"type":"SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL"}'),
			('regular-two', 'ordinary', $2, '{"type":"SECRET_TYPE_OPAQUE"}')`, tenant, foreign)
		Expect(err).NotTo(HaveOccurred())
		list, err := publicv1.NewSecretsClient(client).List(token, &publicv1.SecretsListRequest{})
		Expect(err).NotTo(HaveOccurred())
		var visibleSecrets []string
		for _, item := range list.GetItems() {
			visibleSecrets = append(visibleSecrets, item.GetId())
		}
		Expect(visibleSecrets).To(ConsistOf("protected-one", "regular-two"))

		claims["preferred_username"] = "renamed-user"
		_, err = users.List(newCaller(claims), &publicv1.UsersListRequest{})
		Expect(err).NotTo(HaveOccurred())
		claims["preferred_username"] = username
		claims["sub"] = "different-subject"
		_, err = users.List(newCaller(claims), &publicv1.UsersListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		claims["sub"], claims["iss"] = "keycloak-subject", "https://other.example.test"
		_, err = users.List(newCaller(claims), &publicv1.UsersListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		_, err = observer.Exec(ctx, "update role_bindings set deletion_timestamp = now() where id = 'admin-binding'")
		Expect(err).NotTo(HaveOccurred())
		_, err = users.List(token, &publicv1.UsersListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(review(token, publicv1.Users_List_FullMethodName, tenant, "")).To(BeFalse())
	})

	It("requires the matching Keycloak client for private Capabilities and keeps public discovery anonymous", func() {
		public := publicv1.NewCapabilitiesClient(client)
		_, err := public.Get(ctx, &publicv1.CapabilitiesGetRequest{})
		Expect(err).NotTo(HaveOccurred())

		private := privatev1.NewCapabilitiesClient(client)
		_, err = private.Get(ctx, &privatev1.CapabilitiesGetRequest{})
		Expect(status.Code(err)).To(Equal(codes.Unauthenticated))
		for _, name := range []string{"osac-admin", "osac-controller"} {
			claims := jwt.MapClaims{"preferred_username": "service-account-" + name, "azp": "osac-cli"}
			_, err = private.Get(newCaller(claims), &privatev1.CapabilitiesGetRequest{})
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			claims["azp"] = name
			_, err = private.Get(newCaller(claims), &privatev1.CapabilitiesGetRequest{})
			Expect(err).NotTo(HaveOccurred())
			claims["client_id"] = "unrelated-client"
			_, err = private.Get(newCaller(claims), &privatev1.CapabilitiesGetRequest{})
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		}

		_, err = private.Get(caller("cloud-provider-admin"), &privatev1.CapabilitiesGetRequest{})
		Expect(err).NotTo(HaveOccurred())
		_, err = private.Get(caller("tenant-admin"), &privatev1.CapabilitiesGetRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		username := "system:serviceaccount:osac:emergency"
		if contents, err := os.ReadFile(k8sfiles.ServiceAccountNamespace); err == nil && strings.TrimSpace(string(contents)) != "" {
			username = "system:serviceaccount:" + strings.TrimSpace(string(contents)) + ":emergency"
		}
		_, err = private.Get(newCaller(jwt.MapClaims{"sub": username, "kubernetes.io": map[string]any{}}), &privatev1.CapabilitiesGetRequest{})
		Expect(err).NotTo(HaveOccurred())
		_, err = private.Get(newCaller(jwt.MapClaims{"preferred_username": username}), &privatev1.CapabilitiesGetRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	It("releases the reflection authorization transaction and reads the UI backend Role on each stream", func() {
		ui := newCaller(jwt.MapClaims{"preferred_username": "service-account-osac-ui-backend", "azp": "osac-ui-backend"})
		listServices := func(caller context.Context) error {
			GinkgoHelper()
			requestCtx, cancel := context.WithCancel(caller)
			defer cancel()
			stream, err := reflectionv1.NewServerReflectionClient(client).ServerReflectionInfo(requestCtx)
			Expect(err).NotTo(HaveOccurred())
			err = stream.Send(&reflectionv1.ServerReflectionRequest{MessageRequest: &reflectionv1.ServerReflectionRequest_ListServices{}})
			if !errors.Is(err, io.EOF) {
				Expect(err).To(Succeed())
			}
			response, err := stream.Recv()
			if err == nil {
				Expect(response.GetListServicesResponse().GetService()).NotTo(BeEmpty())
			}
			return err
		}
		Expect(listServices(ui)).To(Succeed())
		Expect(status.Code(listServices(caller("tenant-reader")))).To(Equal(codes.PermissionDenied))
		_, err := observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}', '[]') where id = $1`, reflectionRoleID)
		Expect(err).NotTo(HaveOccurred())
		Expect(status.Code(listServices(ui))).To(Equal(codes.PermissionDenied))
	})

	It("preserves the isolated AAP and CSI grants with a live database", func() {
		aap := newCaller(jwt.MapClaims{
			"preferred_username": "service-account-osac-aap-secret-reader", "azp": "osac-aap-secret-reader",
			"client_id": "osac-aap-secret-reader", "iss": "https://issuer.example.test", "aud": auth.Audience,
			"groups": []any{"admins"}, "realm_access": map[string]any{"roles": []any{"cloud-provider-admin"}},
		})
		_, err := observer.Exec(ctx, `insert into secrets (id, name, tenant, data) values
    ('ordinary-secret', 'ordinary', $1, '{"type":"SECRET_TYPE_OPAQUE","backend":"SECRET_BACKEND_VAULT"}'),
    ('protected-secret', 'protected', $1, '{"type":"SECRET_TYPE_SERVICE_ACCOUNT_CREDENTIAL","backend":"SECRET_BACKEND_VAULT"}')`, tenant)
		Expect(err).NotTo(HaveOccurred())
		secretStore.EXPECT().Fetch(gomock.Any(), tenant, "", "ordinary").Return(map[string][]byte{"value": []byte("fixture")}, nil)
		secrets := privatev1.NewSecretsClient(client)
		ordinary, err := secrets.Get(aap, privatev1.SecretsGetRequest_builder{Id: "ordinary-secret"}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(ordinary.GetObject().GetData()).To(HaveKey("value"))
		_, err = secrets.Get(aap, privatev1.SecretsGetRequest_builder{Id: "protected-secret"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = secrets.List(aap, &privatev1.SecretsListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		csi := caller("osac-csi-driver")
		_, err = privatev1.NewVolumesClient(client).List(csi, &privatev1.VolumesListRequest{})
		Expect(err).NotTo(HaveOccurred())
		_, err = privatev1.NewRolesClient(client).List(csi, &privatev1.RolesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	It("applies managed account Role edits, permission limits, and revocation with the same token", func() {
		const accountID = "835dc0e0-ad4a-4f50-9cff-7335f7331e3c"
		_, err := observer.Exec(ctx, `insert into secrets (id, name, tenant, annotations, data)
    values ('account-credential', 'account-credential', $1,
      jsonb_build_object('osac.openshift.io/tenant', $1::text, 'osac.openshift.io/owner-reference', $2::text), '{}')`, tenant, accountID)
		Expect(err).NotTo(HaveOccurred())
		_, err = observer.Exec(ctx, `insert into service_accounts (id, name, tenant, annotations, data)
    values ($2, 'automation', $1, jsonb_build_object('osac.openshift.io/tenant', $1::text),
      '{"status":{"state":"SERVICE_ACCOUNT_STATE_READY","keycloak_client_uuid":"00000000-0000-4000-8000-000000000001","client_secret":{"id":"account-credential"}}}')`, tenant, accountID)
		Expect(err).NotTo(HaveOccurred())
		clientID := serviceaccounts.ClientID(tenant, accountID)
		machine := newCaller(jwt.MapClaims{
			"azp": clientID, "client_id": clientID, "osac_tenant": tenant,
			"groups": []any{"admins"}, "realm_access": map[string]any{"roles": []any{"cloud-provider-admin"}},
			"organization": []any{foreign},
		})
		roles := publicv1.NewRolesClient(client)
		check := func(want bool) {
			GinkgoHelper()
			_, err := roles.List(machine, &publicv1.RolesListRequest{})
			if want {
				Expect(err).NotTo(HaveOccurred())
				Expect(review(machine, publicv1.Roles_List_FullMethodName, tenant, "")).To(BeTrue())
				Expect(review(machine, publicv1.Roles_List_FullMethodName, foreign, "")).To(BeFalse())
			} else {
				Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
			}
		}
		check(false)
		for _, roleID := range []string{automationRoleID, tenantAdminRoleID, tenantIDPManagerRoleID} {
			_, err := observer.Exec(ctx, `insert into role_bindings (id, name, tenant, data)
     values ('managed-binding', 'managed-binding', $1, jsonb_build_object('spec', jsonb_build_object(
       'role', jsonb_build_object('id', $2::text),
       'service_accounts', jsonb_build_array(jsonb_build_object('id', $3::text)))))`, tenant, roleID, accountID)
			Expect(err).NotTo(HaveOccurred())
			check(true)
			if roleID == tenantAdminRoleID {
				response, err := publicv1.NewProjectsClient(client).Create(machine,
					publicv1.ProjectsCreateRequest_builder{Object: publicv1.Project_builder{
						Metadata: publicv1.Metadata_builder{Name: "managed-project", Tenant: tenant}.Build(),
						Spec:     publicv1.ProjectSpec_builder{Title: "Managed project"}.Build(),
					}.Build()}.Build())
				Expect(err).NotTo(HaveOccurred())
				var actor []byte
				Expect(observer.QueryRow(ctx, `select actor from changes
					where "table" = 'projects' and op = 'INSERT' and data->>'id' = $1`,
					response.GetObject().GetId()).Scan(&actor)).To(Succeed())
				Expect(actor).To(MatchJSON(fmt.Sprintf(
					`{"service_account":{"id":%q,"name":"automation","tenant":%q}}`, accountID, tenant)))
			}
			Expect(review(machine, publicv1.QuotaUsage_Get_FullMethodName, tenant, "")).To(BeTrue())
			Expect(review(machine, publicv1.Notifications_Update_FullMethodName, tenant, "")).To(BeTrue())
			Expect(review(machine, publicv1.Roles_Create_FullMethodName, tenant, "")).To(BeFalse())
			Expect(review(machine, publicv1.RoleBindings_Create_FullMethodName, tenant, "")).To(Equal(roleID == tenantAdminRoleID))
			_, err = privatev1.NewCapabilitiesClient(client).Get(machine, &privatev1.CapabilitiesGetRequest{})
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			// Keep the review method itself granted while revoking the target permission.
			var original []byte
			Expect(observer.QueryRow(ctx, `select data from roles where id = $1`, roleID).Scan(&original)).To(Succeed())
			_, err = observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}', (
      select jsonb_agg(rule) from jsonb_array_elements(data #> '{spec,permissions}') rule
      where rule ->> 'service' <> 'osac.public.roles')) where id = $1`, roleID)
			Expect(err).NotTo(HaveOccurred())
			check(false)
			Expect(review(machine, publicv1.Roles_List_FullMethodName, tenant, "")).To(BeFalse())
			_, err = observer.Exec(ctx, `update roles set data = $2 where id = $1`, roleID, original)
			Expect(err).NotTo(HaveOccurred())
			check(true)

			_, err = observer.Exec(ctx, `delete from role_bindings where id = 'managed-binding'`)
			Expect(err).NotTo(HaveOccurred())
			check(false)
		}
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
		for _, role := range []string{"", "tenant-reader", "tenant-idp-manager", "tenant-admin"} {
			Expect(review(caller(role), publicv1.QuotaUsage_Get_FullMethodName, tenant, "")).To(BeTrue(), role)
		}
		Expect(review(caller("tenant-admin"), publicv1.QuotaLimits_Create_FullMethodName, tenant, "")).To(BeTrue())
		Expect(review(caller("tenant-admin"), publicv1.QuotaDefaultLimits_Update_FullMethodName, tenant, "")).To(BeFalse())

		providerReader := caller(auth.CloudProviderReaderRole)
		tenantReader := caller(auth.TenantReaderRole)
		Expect(review(providerReader, publicv1.QuotaUsage_Get_FullMethodName, auth.SystemTenant, "")).To(BeTrue())
		Expect(review(providerReader, publicv1.QuotaDefaultLimits_List_FullMethodName, auth.SystemTenant, "")).To(BeTrue())
		Expect(review(providerReader, publicv1.QuotaDefaultLimits_List_FullMethodName, tenant, "")).To(BeFalse())
		defaults := publicv1.NewQuotaDefaultLimitsClient(client)
		_, err := defaults.List(providerReader, &publicv1.QuotaDefaultLimitsListRequest{})
		Expect(err).ToNot(HaveOccurred())
		_, err = defaults.List(tenantReader, &publicv1.QuotaDefaultLimitsListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		for _, reader := range []struct {
			ctx    context.Context
			tenant string
		}{
			{tenantReader, tenant},
			{providerReader, auth.SystemTenant},
		} {
			Expect(review(reader.ctx, publicv1.Roles_Create_FullMethodName, reader.tenant, "")).To(BeFalse())
			_, err := publicv1.NewRolesClient(client).Create(reader.ctx, publicv1.RolesCreateRequest_builder{
				Object: publicv1.Role_builder{
					Metadata: publicv1.Metadata_builder{Tenant: reader.tenant, Name: "denied"}.Build(),
					Spec:     publicv1.RoleSpec_builder{Title: "Denied"}.Build(),
				}.Build(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		}
	})

	It("grants the provider IdP manager access to system identity providers", func() {
		manager := caller(auth.CloudProviderIDPManagerRole)
		providers := publicv1.NewIdentityProvidersClient(client)
		response, err := providers.Create(manager, publicv1.IdentityProvidersCreateRequest_builder{
			Object: publicv1.IdentityProvider_builder{
				Metadata: publicv1.Metadata_builder{Tenant: auth.SystemTenant, Name: "system-idp"}.Build(),
				Spec: publicv1.IdentityProviderSpec_builder{
					Title: "System identity provider",
					Oidc: publicv1.OidcConfig_builder{
						AuthorizationUrl: "https://example.com/auth",
						TokenUrl:         "https://example.com/token",
						ClientId:         "system-idp-client",
						Issuer:           "https://example.com",
					}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(Succeed())
		Expect(response.GetObject().GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))

		_, err = publicv1.NewComputeInstancesClient(client).List(manager, &publicv1.ComputeInstancesListRequest{})
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		// Revoking the live Role grant also revokes cross-tenant access for this JWT.
		_, err = observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}', '[]') where id = $1`,
			providerIDPManagerRoleID)
		Expect(err).To(Succeed())
		_, err = providers.Get(manager, publicv1.IdentityProvidersGetRequest_builder{Id: response.GetObject().GetId()}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
	})

	It("keeps combined provider IdP manager and tenant admin grants scoped by RPC", func() {
		const username = "provider-and-tenant-admin"
		user := storeUser(username, tenant, username)
		storeBinding("provider-manager", tenant, user, auth.CloudProviderIDPManagerRole)
		storeBinding("tenant-admin", tenant, user, auth.TenantAdminRole)
		manager := newCaller(jwt.MapClaims{
			"username": username, "organization": []any{tenant}, "iss": broker, "sub": username,
		})
		Expect(review(manager, publicv1.IdentityProviders_Create_FullMethodName, auth.SystemTenant, "")).To(BeTrue())
		Expect(review(manager, publicv1.QuotaLimits_Create_FullMethodName, tenant, "")).To(BeTrue())
		Expect(review(manager, publicv1.QuotaLimits_Create_FullMethodName, foreign, "")).To(BeFalse())

		bindings := publicv1.NewRoleBindingsClient(client)
		bind := func(target, name string) error {
			_, err := bindings.Create(manager, publicv1.RoleBindingsCreateRequest_builder{
				Object: publicv1.RoleBinding_builder{
					Metadata: publicv1.Metadata_builder{Tenant: target, Name: "test-binding"}.Build(),
					Spec: publicv1.RoleBindingSpec_builder{
						Role: publicv1.RoleReference_builder{Name: name}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			return err
		}
		Expect(status.Code(bind(auth.SystemTenant, "cloud-provider-reader"))).To(Equal(codes.PermissionDenied))
		Expect(status.Code(bind(foreign, "tenant-reader"))).To(Equal(codes.PermissionDenied))
		err := bind(tenant, auth.CloudProviderIDPManagerRole)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(status.Convert(err).Message()).To(ContainSubstring("only platform administrators may delegate"))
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
		userID := storeUser("local-binding-user", tenant, "local-binding-user")
		binding, err := bindings.Create(admin, publicv1.RoleBindingsCreateRequest_builder{
			Object: publicv1.RoleBinding_builder{
				Metadata: publicv1.Metadata_builder{Tenant: tenant, Name: "local-binding"}.Build(),
				Spec: publicv1.RoleBindingSpec_builder{
					Role:  publicv1.RoleReference_builder{Id: role.GetId()}.Build(),
					Users: []*publicv1.UserReference{publicv1.UserReference_builder{Id: userID}.Build()},
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).To(Succeed())
		_, err = bindings.Delete(admin, publicv1.RoleBindingsDeleteRequest_builder{Id: binding.GetObject().GetId()}.Build())
		Expect(err).To(Succeed())

		_, err = roles.Delete(admin, publicv1.RolesDeleteRequest_builder{Id: role.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())

		// Shrinking the provider role's rules must never make its platform assignment delegable.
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
		_, err := observer.Exec(ctx, `insert into projects (id, name, tenant, project, data) values
      ('team-id', 'team', $1, '', '{}'),
      ('foreign-team-id', 'team', $2, '', '{}')`, tenant, foreign)
		Expect(err).ToNot(HaveOccurred())

		projects := publicv1.NewProjectsClient(client)
		request := publicv1.ProjectsGetRequest_builder{Id: "team-id"}.Build()
		foreignRequest := publicv1.ProjectsGetRequest_builder{Id: "foreign-team-id"}.Build()
		_, err = projects.Get(caller(""), request)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		admin := caller("tenant-admin")
		_, err = projects.Get(admin, request)
		Expect(err).ToNot(HaveOccurred())
		_, err = projects.Get(admin, foreignRequest)
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(review(admin, publicv1.Projects_Get_FullMethodName, tenant, "team")).To(BeTrue())
		Expect(review(admin, publicv1.Projects_Get_FullMethodName, foreign, "team")).To(BeFalse())

		_, err = observer.Exec(ctx, `update roles set data = jsonb_set(data, '{spec,permissions}',
			'[{"service":"osac.public.selfsubjectaccessreviews","methods":["create"]}]')
			where id = $1`, tenantUserRoleID)
		Expect(err).ToNot(HaveOccurred())
		member := func(group string) context.Context {
			return newCaller(jwt.MapClaims{
				"iss": broker, "sub": "team-" + group, "username": "team-" + group, "organization": map[string]any{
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
			"iss": broker, "sub": "manager-in-one-tenant", "username": "manager-in-one-tenant",
			"organization": map[string]any{
				tenant:  map[string]any{"groups": []any{"/team/system:managers"}},
				foreign: map[string]any{"groups": []any{}},
			},
		})
		Expect(review(manager, publicv1.ProjectMemberships_Create_FullMethodName, tenant, "team")).To(BeTrue())
		Expect(review(manager, publicv1.ProjectMemberships_Create_FullMethodName, foreign, "team")).To(BeFalse())
		_, err = projects.Get(manager, foreignRequest)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = projects.Delete(manager, publicv1.ProjectsDeleteRequest_builder{Id: "foreign-team-id"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = observer.Exec(ctx, `insert into project_memberships (id, name, tenant, project, data) values
      ('team-membership', 'membership', $1, 'team', '{}'),
      ('foreign-membership', 'membership', $2, 'team', '{}')`, tenant, foreign)
		Expect(err).NotTo(HaveOccurred())
		projectMemberships := publicv1.NewProjectMembershipsClient(client)
		_, err = projectMemberships.Get(manager, publicv1.ProjectMembershipsGetRequest_builder{Id: "team-membership"}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = projectMemberships.Get(manager, publicv1.ProjectMembershipsGetRequest_builder{Id: "foreign-membership"}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = projectMemberships.Delete(manager, publicv1.ProjectMembershipsDeleteRequest_builder{Id: "team-membership"}.Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = projects.Delete(manager, publicv1.ProjectsDeleteRequest_builder{Id: "team-id"}.Build())
		Expect(err).NotTo(HaveOccurred())
	})

	Describe("Documents owner authorization", func() {
		var (
			privateDocuments privatev1.DocumentsClient
			publicDocuments  publicv1.DocumentsClient
		)

		stringPtr := func(value string) *string { return &value }
		int32Ptr := func(value int32) *int32 { return &value }

		insertProject := func(id, tenantName, name string) {
			GinkgoHelper()
			_, err := observer.Exec(ctx, `insert into projects (id, name, tenant, project, data)
				values ($1, $3::ltree, $2, ''::ltree, '{}')`, id, tenantName, name)
			Expect(err).ToNot(HaveOccurred())
		}

		insertSharedTemplate := func(id, name string) {
			GinkgoHelper()
			_, err := observer.Exec(ctx, `insert into cluster_templates (id, name, tenant, project, data)
				values ($1, $2, 'shared', ''::ltree, '{}')`, id, name)
			Expect(err).ToNot(HaveOccurred())
		}

		projectOwner := func(id string) *privatev1.DocumentOwner {
			return privatev1.DocumentOwner_builder{
				Project: privatev1.DocumentProjectOwner_builder{Id: id}.Build(),
			}.Build()
		}

		templateOwner := func(id string) *privatev1.DocumentOwner {
			return privatev1.DocumentOwner_builder{
				ClusterTemplate: privatev1.DocumentClusterTemplateOwner_builder{Id: id}.Build(),
			}.Build()
		}

		newDocument := func(
			id, name, tenantName string, owner *privatev1.DocumentOwner,
		) *privatev1.Document {
			return privatev1.Document_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name:   name,
					Tenant: tenantName,
				}.Build(),
				Spec: privatev1.DocumentSpec_builder{
					Owner:    owner,
					Fallback: stringPtr("en-US"),
					Variants: map[string]*privatev1.DocumentVariant{
						"en-US": privatev1.DocumentVariant_builder{Title: "Guide"}.Build(),
					},
				}.Build(),
			}.Build()
		}

		createDocument := func(caller context.Context, document *privatev1.Document) *privatev1.Document {
			GinkgoHelper()
			response, err := privateDocuments.Create(caller, privatev1.DocumentsCreateRequest_builder{
				Object: document,
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			return response.GetObject()
		}

		projectMemberCaller := func(username, groupName string) context.Context {
			GinkgoHelper()
			user := storeUser(username, tenant, username)
			storeBinding(username+"-binding", tenant, user, auth.TenantUser)
			return newCaller(jwt.MapClaims{
				"iss": broker, "sub": username, "username": username,
				"organization": map[string]any{
					tenant: map[string]any{"groups": []any{"/docs-a/system:" + groupName}},
				},
			})
		}

		BeforeEach(func() {
			privateDocuments = privatev1.NewDocumentsClient(client)
			publicDocuments = publicv1.NewDocumentsClient(client)
		})

		It("lets a project manager mutate while viewers and document-only roles cannot", func() {
			insertProject("docs-a", tenant, "docs-a")
			created := createDocument(caller("cloud-provider-admin"), newDocument(
				"project-doc", "project-doc", tenant, projectOwner("docs-a"),
			))

			manager := projectMemberCaller("doc-manager", "managers")
			viewer := projectMemberCaller("doc-viewer", "viewers")

			_, err := publicDocuments.Get(viewer, publicv1.DocumentsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updated := newDocument(
				created.GetId(), "project-doc", tenant, projectOwner("docs-a"),
			)
			updated.GetSpec().GetVariants()["en-US"].SetTitle("Updated guide")

			_, err = privateDocuments.Update(manager, privatev1.DocumentsUpdateRequest_builder{
				Object: updated,
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			_, err = privateDocuments.Update(viewer, privatev1.DocumentsUpdateRequest_builder{
				Object: updated,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			_, err = observer.Exec(ctx, `insert into roles (id, name, tenant, data)
				values ('11111111-1111-4222-8222-111111111111', 'documents-only', $1,
				jsonb_build_object(
					'spec', jsonb_build_object(
						'title', 'Documents only',
						'permissions', '[{"service":"osac.private.documents","methods":["update"]}]'::jsonb
					),
					'status', jsonb_build_object('state', 'ROLE_STATE_READY')
				))`, tenant)
			Expect(err).ToNot(HaveOccurred())
			documentsOnlyUser := storeUser("documents-only-user", tenant, "documents-only-user")
			storeBinding("documents-only-binding", tenant, documentsOnlyUser, "documents-only")
			documentsOnly := newCaller(jwt.MapClaims{
				"iss": broker, "sub": "documents-only-user", "username": "documents-only-user",
				"organization": map[string]any{
					tenant: map[string]any{"groups": []any{"/docs-a/system:viewers"}},
				},
			})
			_, err = privateDocuments.Update(documentsOnly, privatev1.DocumentsUpdateRequest_builder{
				Object: updated,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			_, err = privateDocuments.Delete(viewer, privatev1.DocumentsDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

			_, err = privateDocuments.Delete(manager, privatev1.DocumentsDeleteRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			var description *string
			Expect(observer.QueryRow(ctx, `select description from projects where id = 'docs-a'`).
				Scan(&description)).To(Succeed())
			Expect(description).To(BeNil())
		})

		It("follows shared-owner read visibility and blocks tenant updates", func() {
			insertSharedTemplate("shared-doc-template", "shared-doc-template")
			created := createDocument(caller("cloud-provider-admin"), newDocument(
				"shared-doc", "shared-doc", auth.SharedTenant, templateOwner("shared-doc-template"),
			))

			_, err := publicDocuments.Get(caller("tenant-user"), publicv1.DocumentsGetRequest_builder{
				Id: created.GetId(),
			}.Build())
			Expect(err).ToNot(HaveOccurred())

			updated := newDocument(
				created.GetId(), "shared-doc", auth.SharedTenant, templateOwner("shared-doc-template"),
			)
			_, err = privateDocuments.Update(caller("tenant-admin"), privatev1.DocumentsUpdateRequest_builder{
				Object: updated,
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		})

		It("filters hidden owners before pagination and isolates tenants", func() {
			insertProject("docs-a", tenant, "docs-a")
			insertProject("docs-b", tenant, "docs-b")
			insertProject("docs-foreign", foreign, "docs-foreign")

			createDocument(caller("cloud-provider-admin"), newDocument(
				"a-hidden", "a-hidden", tenant, projectOwner("docs-b"),
			))
			createDocument(caller("cloud-provider-admin"), newDocument(
				"b-visible", "b-visible", tenant, projectOwner("docs-a"),
			))
			createDocument(caller("cloud-provider-admin"), newDocument(
				"foreign-doc", "foreign-doc", foreign, projectOwner("docs-foreign"),
			))

			viewer := projectMemberCaller("pagination-viewer", "viewers")
			listResponse, err := publicDocuments.List(viewer, publicv1.DocumentsListRequest_builder{
				Limit: int32Ptr(1),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(listResponse.GetTotal()).To(Equal(int32(1)))
			Expect(listResponse.GetItems()).To(HaveLen(1))
			Expect(listResponse.GetItems()[0].GetId()).To(Equal("b-visible"))

			_, err = publicDocuments.Get(viewer, publicv1.DocumentsGetRequest_builder{
				Id: "a-hidden",
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))

			_, err = publicDocuments.Get(viewer, publicv1.DocumentsGetRequest_builder{
				Id: "foreign-doc",
			}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound))
		})

		It("serializes concurrent direct creates for one owner", func() {
			insertProject("docs-concurrent", tenant, "docs-concurrent")
			owner := projectOwner("docs-concurrent")
			admin := caller("cloud-provider-admin")
			first := newDocument("concurrent-a", "concurrent-a", tenant, owner)
			second := newDocument("concurrent-b", "concurrent-b", tenant, owner)

			results := make(chan error, 2)
			create := func(document *privatev1.Document) {
				_, err := privateDocuments.Create(admin, privatev1.DocumentsCreateRequest_builder{
					Object: document,
				}.Build())
				results <- err
			}
			go create(first)
			go create(second)
			firstErr, secondErr := <-results, <-results

			createErrors := []error{firstErr, secondErr}
			successes := 0
			conflicts := 0
			for _, err := range createErrors {
				switch {
				case err == nil:
					successes++
				case status.Code(err) == codes.AlreadyExists:
					conflicts++
				}
			}
			Expect(successes).To(Equal(1))
			Expect(conflicts).To(Equal(1))

			var winnerID string
			Expect(observer.QueryRow(ctx, `select description from projects where id = 'docs-concurrent'`).
				Scan(&winnerID)).To(Succeed())
			Expect(winnerID).To(SatisfyAny(Equal("concurrent-a"), Equal("concurrent-b")))

			var documentCount int
			Expect(observer.QueryRow(ctx, `select count(*) from documents
				where id in ('concurrent-a', 'concurrent-b')`).Scan(&documentCount)).To(Succeed())
			Expect(documentCount).To(Equal(1))
		})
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

// reflectionTransactionProbe checks the PostgreSQL connection before the v1 reflection handler.
type reflectionTransactionProbe struct {
	reflectionv1.ServerReflectionServer
	acquired func() int32
}

func (s reflectionTransactionProbe) ServerReflectionInfo(stream grpc.BidiStreamingServer[reflectionv1.ServerReflectionRequest, reflectionv1.ServerReflectionResponse]) error {
	if _, err := database.TxFromContext(stream.Context()); err == nil || s.acquired() != 0 {
		return status.Error(codes.Internal, "authorization still holds a PostgreSQL transaction")
	}
	return s.ServerReflectionServer.ServerReflectionInfo(stream)
}
