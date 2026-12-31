/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

// SECURITY: this file is the only regression coverage for the public-filter-oracle boundary
// (dao.FilterTranslator.SetDescriptor, see internal/database/dao/filter_translator.go). Authorization grants
// are checked by gRPC method path and caller identity and have no
// visibility into CEL filter expression content — so this test must never be skipped, excluded from CI, or weakened
// to cover only a fixed list of resources. It discovers every public/private message pair and their private-only
// field paths via protoreflect, so a future resource that forgets to wire SetFilterDesc fails here automatically.
// Discovery is by field name only: a future field that exists on both sides under the same name but with a
// different type (e.g. a private enum smuggled through a same-named public field) is not a case this file can
// generate, since a self-comparison on that path compiles fine against the public descriptor too.
package grpcserver

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	hubscheme "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/scheme"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/metrics"
	"github.com/osac-project/osac/fulfillment-service/internal/packages"
	"github.com/osac-project/osac/fulfillment-service/internal/provisioners"
	"github.com/osac-project/osac/fulfillment-service/internal/recovery"
	"github.com/osac-project/osac/fulfillment-service/internal/requestid"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	"github.com/osac-project/osac/fulfillment-service/internal/serviceaccounts"
	"github.com/osac-project/osac/fulfillment-service/internal/services"
	itesting "github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/validation"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

func TestRegisterServers(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "gRPC server registration package")
}

var (
	ctx               context.Context
	ctrl              *gomock.Controller
	logger            *slog.Logger
	dbContainer       *database.Container
	attribution       *auth.MockAttributionLogic
	tenancy           *auth.MockTenancyLogic
	documentEvaluator *auth.MockAuthorizationEvaluator
	conn              *grpc.ClientConn
	hubScheme         *k8sruntime.Scheme
	tierResolver      servers.TierResolverFunc
	txInterceptor     *database.TxInterceptor
)

var _ = BeforeSuite(func() {
	var err error

	ctrl = gomock.NewController(GinkgoT())
	DeferCleanup(ctrl.Finish)
	documentEvaluator = auth.NewMockAuthorizationEvaluator(ctrl)

	logger, err = logging.NewLogger().
		SetLevel(slog.LevelDebug.String()).
		SetWriter(GinkgoWriter).
		Build()
	Expect(err).ToNot(HaveOccurred())

	attribution = auth.NewMockAttributionLogic(ctrl)
	attribution.EXPECT().DetermineAssignedCreator(gomock.Any()).
		Return("system", nil).
		AnyTimes()

	tenancy = auth.NewMockTenancyLogic(ctrl)
	tenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
		Return(auth.AllTenants, nil).
		AnyTimes()
	tenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
		Return(auth.SystemTenant, nil).
		AnyTimes()
	tenancy.EXPECT().DetermineVisibility(gomock.Any()).
		Return(auth.TotalVisibility(), nil).
		AnyTimes()

	// Start the containerized database:
	startupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dbContainer, err = database.NewContainer().
		SetLogger(logger).
		Build()
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(func(ctx context.Context) {
		err := dbContainer.Stop(ctx)
		Expect(err).ToNot(HaveOccurred())
	})
	err = dbContainer.Start(startupCtx)
	Expect(err).ToNot(HaveOccurred())

	ctx = context.Background()

	// Prepare the database pool:
	db, err := dbContainer.NewInstance().Build()
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(db.Close)
	pool, err := db.Pool(ctx)
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(pool.Close)

	// Create the transaction manager and interceptor, exactly as production wires them in
	// start_grpc_server_cmd.go's run(). This is load-bearing, not incidental setup: GenericDAO's ListRequest.Do()
	// calls database.TxFromContext(ctx) and fails with Internal before ever reaching filter translation if no
	// transaction has been injected into the request context. Driving a real grpc.ClientConn means the server
	// must inject its own per-request transaction via this interceptor.
	txManager, err := database.NewTxManager().
		SetLogger(logger).
		SetPool(pool).
		Build()
	Expect(err).ToNot(HaveOccurred())
	txInterceptor, err = database.NewTxInterceptor().
		SetLogger(logger).
		SetManager(txManager).
		Build()
	Expect(err).ToNot(HaveOccurred())

	// Create the panic interceptor, exactly as production wires it in start_grpc_server_cmd.go's run(). Ginkgo's
	// GinkgoRecover in Server.Start() only guards the top-level Serve() goroutine, not the per-request goroutines
	// grpc-go spawns internally, so without this a handler panic in any of the 28+ servers registered below would
	// crash the whole test binary instead of failing one spec.
	panicInterceptor, err := recovery.NewGrpcPanicInterceptor().
		SetLogger(logger).
		Build()
	Expect(err).ToNot(HaveOccurred())

	hubScheme, err = hubscheme.NewHub()
	Expect(err).ToNot(HaveOccurred())
	metricsRegisterer := prometheus.NewRegistry()

	// Create the storage tiers and backends DAOs and the tier resolver, exactly as production wires them in
	// start_grpc_server_cmd.go's run(), for the private volumes server's mandatory SetTierResolver dependency.
	storageTiersDAO, err := dao.NewGenericDAO[*privatev1.StorageTier]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	storageBackendsDAO, err := dao.NewGenericDAO[*privatev1.StorageBackend]().
		SetLogger(logger).
		SetTenancyLogic(tenancy).
		Build()
	Expect(err).ToNot(HaveOccurred())
	tierResolver = newDAOTierResolver(storageTiersDAO, storageBackendsDAO)

	// Create the private users server, exactly as production does in start_grpc_server_cmd.go's run(). It's
	// constructed outside RegisterResourceServers there because the JIT provisioning interceptor needs it before
	// the interceptor chain is built — see ResourceServerDeps.PrivateUsersServer's doc comment. Production publishes
	// the installation's networking settings before this first build; the tests publish the defaults here so the
	// shared quota parts derive them, and so networking servers built below don't silently get networking disabled.
	networkingSettings := servers.DefaultNetworkingSettings()
	servers.SetInstallationNetworkingSettings(&networkingSettings)
	privateUsersServer, err := servers.NewPrivateUsersServer().
		SetLogger(logger).
		SetAttributionLogic(attribution).
		SetTenancyLogic(tenancy).
		SetMetricsRegisterer(metricsRegisterer).
		Build()
	Expect(err).ToNot(HaveOccurred())

	// Start a real gRPC server with the transaction and reference interceptors production uses, and
	// register every filterable resource through the same function production calls:
	referenceValidator, err := newReferenceValidator(logger, tenancy, metricsRegisterer)
	Expect(err).ToNot(HaveOccurred())
	server := itesting.NewServer(grpc.ChainUnaryInterceptor(
		panicInterceptor.UnaryServer,
		txInterceptor.UnaryServer,
		referenceValidator.UnaryServer,
	))
	DeferCleanup(server.Stop)
	_, err = RegisterResourceServers(ctx, server.Registrar(), ResourceServerDeps{
		Logger:                  logger,
		PrivateAttributionLogic: attribution,
		PublicAttributionLogic:  attribution,
		TenancyLogic:            tenancy,
		AuthorizationEvaluator:  documentEvaluator,
		MetricsRegisterer:       metricsRegisterer,
		HubScheme:               hubScheme,
		SecretStore:             vault.NewMockSecretStore(ctrl),
		TierResolver:            tierResolver,
		PrivateUsersServer:      privateUsersServer,
		Services:                &services.Flags{CaaS: true, VMaaS: true, BMaaS: true, MaaS: true},
		NetworkingSettings:      servers.DefaultNetworkingSettings(),
	})
	Expect(err).ToNot(HaveOccurred())
	server.Start()

	conn, err = grpc.NewClient(
		server.Address(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	Expect(err).ToNot(HaveOccurred())
	DeferCleanup(conn.Close)
})

// filterOracleCase describes one private-only field path found on a resource that has a public List RPC.
type filterOracleCase struct {
	resourceName string
	fieldPath    string
	methodPath   string
	requestDesc  protoreflect.MessageDescriptor
	responseDesc protoreflect.MessageDescriptor
	filterField  protoreflect.FieldDescriptor
}

// resourcesExcludedFromDiscovery lists resources deliberately not reachable through RegisterResourceServers, so
// the static discovery below must not generate cases for them. Users is excluded because its private half is
// built early (for JIT provisioning, before RegisterResourceServers is even called) and its public half is built
// afterward in run() — a targeted filter-oracle regression test for Users (covering the private-only
// UserStatus.keycloak_user_id field) is added separately in users_server_test.go as part of this same fix.
// BillingAccount and TenantBillingAssignment are registered separately through registerBillingResourceServers,
// sharing the configured provider between their public/private servers. Both use GenericDAO with public filter
// descriptors; their targeted filter regressions live in the corresponding billing server suites. Document is
// also covered by a targeted public-read test below because its public reads are intentionally disabled.
// AuditRecord uses a dedicated List server and has no private counterpart.
var resourcesExcludedFromDiscovery = map[string]bool{
	"User":                    true,
	"Document":                true,
	"BillingAccount":          true,
	"TenantBillingAssignment": true,
	"PriceEstimate":           true,
	"AuditRecord":             true,
}

var _ = Describe("Registered billing scaffolds", func() {
	It("keeps scaffolds unimplemented and denies them to non-admins before provider access", func(ctx context.Context) {
		fake := billingfake.New(billingfake.Scenario{})
		newClient := func(interceptors ...grpc.UnaryServerInterceptor) *grpc.ClientConn {
			interceptors = append([]grpc.UnaryServerInterceptor{txInterceptor.UnaryServer}, interceptors...)
			server := itesting.NewServer(grpc.ChainUnaryInterceptor(interceptors...))
			DeferCleanup(server.Stop)
			Expect(registerBillingResourceServers(ctx, server.Registrar(), logger, fake.Provider(), tenancy, nil)).To(Succeed())
			server.Start()
			client, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(client.Close)
			return client
		}
		methods := []struct {
			method   string
			request  proto.Message
			response proto.Message
		}{
			{privatev1.BillingAccounts_Get_FullMethodName, &privatev1.BillingAccountsGetRequest{}, &privatev1.BillingAccountsGetResponse{}},
			{privatev1.BillingAccounts_Create_FullMethodName, &privatev1.BillingAccountsCreateRequest{}, &privatev1.BillingAccountsCreateResponse{}},
			{privatev1.BillingAccounts_Delete_FullMethodName, &privatev1.BillingAccountsDeleteRequest{}, &privatev1.BillingAccountsDeleteResponse{}},
			{privatev1.TenantBillingAssignments_Delete_FullMethodName, &privatev1.TenantBillingAssignmentsDeleteRequest{}, &privatev1.TenantBillingAssignmentsDeleteResponse{}},
		}
		// Without authorization, these registered methods must still be the generated scaffolds, not CRUD handlers.
		raw := newClient()
		for _, method := range methods {
			err := raw.Invoke(ctx, method.method, method.request, method.response)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unimplemented), method.method)
		}
		Expect(fake.Calls()).To(BeEmpty())

		evaluator, err := auth.NewEvaluator().Build()
		Expect(err).ToNot(HaveOccurred())
		authz, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
		Expect(err).ToNot(HaveOccurred())
		referenceValidator, err := newReferenceValidator(logger, tenancy, prometheus.NewRegistry())
		Expect(err).ToNot(HaveOccurred())
		for _, persona := range []struct {
			username string
			groups   []any
			admin    bool
		}{
			{"billing-admin", []any{"admins"}, false},
			{"service-account-osac-admin", nil, true},
			{"service-account-osac-controller", nil, true},
			{"tenant-user", nil, false},
		} {
			token := itesting.MakeTokenObject(nil, jwt.MapClaims{
				"username": persona.username, "azp": strings.TrimPrefix(persona.username, "service-account-"), "groups": persona.groups, "organization": []any{"tenant-a"},
			})
			validator := auth.NewMockJwtValidator(ctrl)
			validator.EXPECT().Validate(gomock.Any(), token.Raw).Return(token, nil).AnyTimes()
			authn, err := auth.NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).
				SetSubjectResolver(evaluator).Build()
			Expect(err).ToNot(HaveOccurred())
			client := newClient(authn.UnaryServer, authz.UnaryServer, referenceValidator.UnaryServer)
			caller := metadata.NewOutgoingContext(ctx, metadata.Pairs(auth.Authorization, "Bearer "+token.Raw))
			for _, method := range methods {
				err := client.Invoke(caller, method.method, method.request, method.response)
				if persona.admin {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unimplemented), persona.username+" "+method.method)
				} else {
					Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied), persona.username+" "+method.method)
				}
			}
			// Positive control: the reviewed Get path reaches the real handler's required-id check for admins.
			_, err = privatev1.NewTenantBillingAssignmentsClient(client).Get(caller, &privatev1.TenantBillingAssignmentsGetRequest{})
			if persona.admin {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(grpcstatus.Convert(err).Message()).To(Equal("id is required"))
			} else {
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			}
			Expect(fake.Calls()).To(BeEmpty(), persona.username)
		}
	})

	It("guards both estimate RPC surfaces when billing is disabled", func(ctx context.Context) {
		fake := billingfake.New(billingfake.Scenario{})
		provider := billing.NewProvider("", fake, nil)
		availability := servers.NewBillingAvailabilityInterceptor(provider, billingAvailabilityMethods()...)
		server := itesting.NewServer(grpc.ChainUnaryInterceptor(txInterceptor.UnaryServer, availability))
		DeferCleanup(server.Stop)
		Expect(registerBillingResourceServers(ctx, server.Registrar(), logger, provider, tenancy, nil)).To(Succeed())
		server.Start()
		client, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)

		_, privateErr := privatev1.NewPriceEstimatesClient(client).Create(ctx, &privatev1.PriceEstimatesCreateRequest{})
		Expect(grpcstatus.Code(privateErr)).To(Equal(grpccodes.FailedPrecondition))
		Expect(grpcstatus.Convert(privateErr).Message()).To(ContainSubstring("billing is not configured"))
		_, publicErr := publicv1.NewPriceEstimatesClient(client).Create(ctx, &publicv1.PriceEstimatesCreateRequest{})
		Expect(grpcstatus.Code(publicErr)).To(Equal(grpccodes.FailedPrecondition))
		Expect(grpcstatus.Convert(publicErr).Message()).To(ContainSubstring("billing is not configured"))
		Expect(fake.Calls()).To(BeEmpty())
	})
})

var _ = Describe("Production request transaction boundary", func() {
	const tenantID = "request-tenant"
	const foreignTenant = "foreign-tenant"
	var (
		manager     database.TxManager
		observer    *pgx.Conn
		realTenancy auth.TenancyLogic
		newClient   func(*billing.Provider) *grpc.ClientConn
		caller      func(string, bool) context.Context
	)

	BeforeEach(func() {
		db, err := dbContainer.NewInstance().Build()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(db.Close)
		pool, err := db.Pool(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(pool.Close)
		// This connection never belongs to the server pool or its request transaction.
		observer, err = db.Connection(ctx)
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(observer.Close(ctx)).To(Succeed()) })
		for _, tenant := range []string{tenantID, foreignTenant} {
			_, err = observer.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
				values ($1, $1, $1, 'system', '{}')`, tenant)
			Expect(err).ToNot(HaveOccurred())
		}
		manager, err = database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
		Expect(err).ToNot(HaveOccurred())
		realTenancy, err = auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
		Expect(err).ToNot(HaveOccurred())
		localCtrl := gomock.NewController(GinkgoT())
		DeferCleanup(localCtrl.Finish)
		jwtValidator := auth.NewMockJwtValidator(localCtrl)
		tokens := map[string]*jwt.Token{}
		// Only JWT crypto/issuer validation is mocked. The real authn interceptor
		// consumes Bearer metadata; the authorization evaluator constructs the trusted subject.
		jwtValidator.EXPECT().Validate(gomock.Any(), gomock.Any()).DoAndReturn(
			func(_ context.Context, raw string) (*jwt.Token, error) {
				token, ok := tokens[raw]
				if !ok {
					return nil, fmt.Errorf("unknown fixture token")
				}
				return token, nil
			}).AnyTimes()
		caller = func(username string, admin bool) context.Context {
			claims := jwt.MapClaims{"iss": "https://broker.example", "sub": username, "username": username, "organization": []any{tenantID}}
			if admin {
				claims["username"] = "service-account-osac-admin"
				claims["azp"] = "osac-admin"
			}
			token := itesting.MakeTokenObject(nil, claims)
			tokens[token.Raw] = token
			return metadata.NewOutgoingContext(ctx, metadata.Pairs(auth.Authorization, "Bearer "+token.Raw))
		}
		newClient = func(provider *billing.Provider) *grpc.ClientConn {
			registry := prometheus.NewRegistry()
			privateAttribution, err := auth.NewSystemAttributionLogic().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			users, err := servers.NewPrivateUsersServer().SetLogger(logger).
				SetAttributionLogic(privateAttribution).SetTenancyLogic(realTenancy).SetMetricsRegisterer(registry).Build()
			Expect(err).ToNot(HaveOccurred())
			usersDAO, err := dao.NewGenericDAO[*privatev1.User]().SetLogger(logger).SetTenancyLogic(realTenancy).Build()
			Expect(err).ToNot(HaveOccurred())
			publicAttribution, err := auth.NewDefaultAttributionLogic().SetLogger(logger).
				SetUserIDResolver(&userIDResolver{usersDAO: usersDAO}).Build()
			Expect(err).ToNot(HaveOccurred())
			provisioner, err := provisioners.NewUserProvisioner().SetLogger(logger).SetUsersServer(users).Build()
			Expect(err).ToNot(HaveOccurred())
			jit, err := auth.NewGrpcJitProvisioningInterceptor().SetLogger(logger).SetProvisioner(provisioner).Build()
			Expect(err).ToNot(HaveOccurred())
			evaluator, err := auth.NewEvaluator().SetUserRoleBindings("https://broker.example", database.LoadUserRoleBindings).SetManagedServiceAccountResolver(serviceaccounts.ResolveAuthorization).Build()
			Expect(err).ToNot(HaveOccurred())
			projects, err := dao.NewMetadataFetcher().SetLogger(logger).SetTable("projects").Build()
			Expect(err).ToNot(HaveOccurred())
			memberships, err := dao.NewMetadataFetcher().SetLogger(logger).SetTable("project_memberships").Build()
			Expect(err).ToNot(HaveOccurred())
			authz, err := auth.NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).
				SetMetadataFetcher(projects).SetProjectMembershipMetadataFetcher(memberships).Build()
			Expect(err).ToNot(HaveOccurred())
			authn, err := auth.NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(jwtValidator).
				SetSubjectResolver(evaluator).Build()
			Expect(err).ToNot(HaveOccurred())
			refs, err := newReferenceValidator(logger, realTenancy, registry)
			Expect(err).ToNot(HaveOccurred())
			billingAvailability := servers.NewBillingAvailabilityInterceptor(provider,
				billingAvailabilityMethods()...)
			tx, err := database.NewTxInterceptor().SetLogger(logger).SetManager(manager).Build()
			Expect(err).ToNot(HaveOccurred())
			panicInterceptor, err := recovery.NewGrpcPanicInterceptor().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			metricsInterceptor, err := metrics.NewGrpcInterceptor().SetSubsystem("inbound").SetRegisterer(registry).Build()
			Expect(err).ToNot(HaveOccurred())
			loggingInterceptor, err := logging.NewInterceptor().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			validationInterceptor, err := validation.NewProtovalidateInterceptor().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			server := itesting.NewServer(grpc.ChainUnaryInterceptor(
				panicInterceptor.UnaryServer, requestid.UnaryServer, metricsInterceptor.UnaryServer, loggingInterceptor.UnaryServer,
				validationInterceptor.UnaryServer, tx.UnaryServer, authn.UnaryServer,
				authz.UnaryServer, jit.UnaryServer, billingAvailability, refs.UnaryServer,
			))
			DeferCleanup(server.Stop)
			_, err = RegisterResourceServers(ctx, server.Registrar(), ResourceServerDeps{
				Logger: logger, PrivateAttributionLogic: privateAttribution, PublicAttributionLogic: publicAttribution,
				TenancyLogic: realTenancy, AuthorizationEvaluator: documentEvaluator,
				MetricsRegisterer: registry, HubScheme: hubScheme,
				SecretStore: vault.NewMockSecretStore(localCtrl), TierResolver: tierResolver,
				PrivateUsersServer: users, Services: &services.Flags{CaaS: true, VMaaS: true, BMaaS: true, MaaS: true},
			})
			Expect(err).ToNot(HaveOccurred())
			Expect(registerBillingResourceServers(ctx, server.Registrar(), logger, provider,
				realTenancy, registry)).To(Succeed())
			server.Start()
			client, err := grpc.NewClient(server.Address(), grpc.WithTransportCredentials(insecure.NewCredentials()))
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(client.Close)
			return client
		}
	})

	assertUserEffects := func(username, tenant string, expected int) {
		GinkgoHelper()
		var count int
		Expect(observer.QueryRow(ctx, `select count(*) from users where name = $1 and tenant = $2`, username, tenant).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(expected), "committed JIT User")
		Expect(observer.QueryRow(ctx, `select count(*) from changes where "table" = 'users' and data->>'name' = $1`, username).Scan(&count)).To(Succeed())
		Expect(count).To(Equal(expected), "transactional User changes row")
	}

	It("resolves name-only estimate catalog items in the requested tenant on both RPC surfaces", func() {
		catalogName := "estimate-scope-" + uuid.NewString()
		setup := auth.ContextWithSubject(database.TxManagerIntoContext(ctx, manager),
			&auth.Subject{User: "estimate-fixture", Tenants: auth.AllTenants})
		_, err := database.WithNewTx(setup, func(c context.Context) (struct{}, error) {
			computeTemplates, err := dao.NewGenericDAO[*privatev1.ComputeInstanceTemplate]().
				SetLogger(logger).SetTenancyLogic(realTenancy).Build()
			if err != nil {
				return struct{}{}, err
			}
			computeItems, err := dao.NewGenericDAO[*privatev1.ComputeInstanceCatalogItem]().
				SetLogger(logger).SetTenancyLogic(realTenancy).Build()
			if err != nil {
				return struct{}{}, err
			}
			clusterTemplates, err := dao.NewGenericDAO[*privatev1.ClusterTemplate]().
				SetLogger(logger).SetTenancyLogic(realTenancy).Build()
			if err != nil {
				return struct{}{}, err
			}
			clusterItems, err := dao.NewGenericDAO[*privatev1.ClusterCatalogItem]().
				SetLogger(logger).SetTenancyLogic(realTenancy).Build()
			if err != nil {
				return struct{}{}, err
			}
			// The other tenant's items cannot be priced. A lookup that ignores the
			// requested tenant then fails with InvalidArgument, not the billing-account error.
			for _, tenant := range []string{foreignTenant, tenantID} {
				computeTemplateID := uuid.NewString()
				_, err = computeTemplates.Create().SetObject(privatev1.ComputeInstanceTemplate_builder{
					Id: computeTemplateID,
					Metadata: privatev1.Metadata_builder{
						Name: "estimate-template-" + uuid.NewString(), Tenant: tenant,
					}.Build(),
					Title: "Estimate scope fixture",
				}.Build()).Do(c)
				if err != nil {
					return struct{}{}, err
				}
				computeFields := privatev1.ComputeInstanceCatalogItemFields_builder{}.Build()
				if tenant == tenantID {
					computeFields = privatev1.ComputeInstanceCatalogItemFields_builder{
						InstanceType: privatev1.InstanceTypeReferenceFieldPolicy_builder{
							Locked: privatev1.InstanceTypeReference_builder{Name: "small"}.Build(),
						}.Build(),
						BootDisk: privatev1.ComputeInstanceBootDiskFieldPolicies_builder{
							SizeGib: privatev1.Int32FieldPolicy_builder{Locked: proto.Int32(40)}.Build(),
						}.Build(),
					}.Build()
				}
				_, err = computeItems.Create().SetObject(privatev1.ComputeInstanceCatalogItem_builder{
					Id:        uuid.NewString(),
					Metadata:  privatev1.Metadata_builder{Name: catalogName, Tenant: tenant}.Build(),
					Template:  privatev1.ComputeInstanceTemplateReference_builder{Id: computeTemplateID}.Build(),
					Published: true,
					Fields:    computeFields,
				}.Build()).Do(c)
				if err != nil {
					return struct{}{}, err
				}

				clusterTemplateID := uuid.NewString()
				_, err = clusterTemplates.Create().SetObject(privatev1.ClusterTemplate_builder{
					Id: clusterTemplateID,
					Metadata: privatev1.Metadata_builder{
						Name: "estimate-cluster-template-" + uuid.NewString(), Tenant: tenant,
					}.Build(),
					Title: "Estimate scope fixture",
				}.Build()).Do(c)
				if err != nil {
					return struct{}{}, err
				}
				nodeSets := privatev1.ClusterNodeSetMapPolicy_builder{
					Editable: privatev1.EditableClusterNodeSetMap_builder{}.Build(),
				}.Build()
				if tenant == tenantID {
					nodeSets = privatev1.ClusterNodeSetMapPolicy_builder{
						Locked: privatev1.ClusterNodeSetMap_builder{
							Items: map[string]*privatev1.ClusterCatalogNodeSet{
								"workers": privatev1.ClusterCatalogNodeSet_builder{
									Size: 2,
									VirtualMachine: privatev1.ClusterVirtualMachineWorkers_builder{
										InstanceType: privatev1.InstanceTypeReference_builder{Name: "worker"}.Build(),
									}.Build(),
								}.Build(),
							},
						}.Build(),
					}.Build()
				}
				_, err = clusterItems.Create().SetObject(privatev1.ClusterCatalogItem_builder{
					Id:        uuid.NewString(),
					Metadata:  privatev1.Metadata_builder{Name: catalogName, Tenant: tenant}.Build(),
					Template:  privatev1.ClusterTemplateReference_builder{Id: clusterTemplateID}.Build(),
					Published: true,
					Fields: privatev1.ClusterCatalogItemFields_builder{
						NodeSets: nodeSets,
					}.Build(),
				}.Build()).Do(c)
				if err != nil {
					return struct{}{}, err
				}
			}
			return struct{}{}, nil
		})
		Expect(err).NotTo(HaveOccurred())

		estimateClient := newClient(billingfake.New(billingfake.Scenario{}).Provider())
		admin := caller("service-account-osac-admin", true)
		invokeEstimate := func(layer, kind string) error {
			GinkgoHelper()
			prefix := "osac." + layer + ".v1."
			requestType, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(prefix + "PriceEstimatesCreateRequest"))
			Expect(err).NotTo(HaveOccurred())
			responseType, err := protoregistry.GlobalTypes.FindMessageByName(protoreflect.FullName(prefix + "PriceEstimatesCreateResponse"))
			Expect(err).NotTo(HaveOccurred())
			request := requestType.New().Interface()
			body := fmt.Sprintf(`{"tenant_id":%q,"configuration":{"%s":{"catalog_item":{"name":%q}}}}`, tenantID, kind, catalogName)
			Expect(protojson.Unmarshal([]byte(body), request)).To(Succeed())
			return estimateClient.Invoke(admin, "/"+prefix+"PriceEstimates/Create", request, responseType.New().Interface())
		}
		for _, kind := range []string{"compute_instance", "cluster"} {
			for _, layer := range []string{"public", "private"} {
				estimateErr := invokeEstimate(layer, kind)
				Expect(grpcstatus.Code(estimateErr)).To(Equal(grpccodes.FailedPrecondition), layer+" "+kind)
				Expect(grpcstatus.Convert(estimateErr).Message()).To(ContainSubstring("no connected billing account"), layer+" "+kind)
			}
		}
	})

	It("rolls back real eligible JIT writes after missing-reference and ordinary handler errors", func() {
		conn := newClient(billing.NewProvider("", nil, nil))
		client := publicv1.NewRoleBindingsClient(conn)
		for _, failure := range []string{"reference", "filter"} {
			username := "jit-" + failure
			identity := caller(username, false)
			assertUserEffects(username, tenantID, 0)
			var err error
			if failure == "reference" {
				_, err = publicv1.NewComputeInstancesClient(conn).Create(identity, publicv1.ComputeInstancesCreateRequest_builder{Object: publicv1.ComputeInstance_builder{
					Metadata: publicv1.Metadata_builder{Name: "missing-template", Tenant: tenantID}.Build(),
					Spec:     publicv1.ComputeInstanceSpec_builder{Template: publicv1.ComputeInstanceTemplateReference_builder{Name: "missing-template"}.Build()}.Build(),
				}.Build()}.Build())
				Expect(err).To(MatchError(ContainSubstring("missing-template")))
			} else {
				_, err = client.List(identity, publicv1.RoleBindingsListRequest_builder{Filter: new("this.spec.role ==")}.Build())
			}
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			assertUserEffects(username, tenantID, 0)
			// The same identity really is eligible: a successful ordinary RPC commits
			// both the actual provisioner's User and the database trigger's change.
			_, err = client.List(identity, &publicv1.RoleBindingsListRequest{})
			Expect(err).ToNot(HaveOccurred())
			assertUserEffects(username, tenantID, 1)
		}
	})

	It("keeps denied, unconfigured and provider-failed billing discovery free of local effects", func() {
		failed := billingfake.New(billingfake.Scenario{Failures: map[string]billingfake.Failure{
			"ListAccounts": {Reason: billing.ReasonUnavailable, Retryable: true},
		}})
		client := newClient(failed.Provider())
		list := func(identity context.Context, client *grpc.ClientConn) error {
			_, err := privatev1.NewBillingAccountsClient(client).List(identity, &privatev1.BillingAccountsListRequest{})
			return err
		}
		Expect(grpcstatus.Code(list(caller("denied-billing", false), client))).To(Equal(grpccodes.PermissionDenied))
		Expect(failed.Calls()).To(BeEmpty())
		Expect(grpcstatus.Code(list(caller("billing-admin", true), client))).To(Equal(grpccodes.Unavailable))
		Expect(failed.Count("ListAccounts")).To(Equal(1))
		off := newClient(billing.NewProvider("", nil, nil))
		err := list(caller("billing-admin", true), off)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
		Expect(fmt.Sprint(grpcstatus.Convert(err).Details())).To(ContainSubstring("BILLING_NOT_CONFIGURED"))
		assertUserEffects("service-account-osac-admin", auth.SystemTenant, 0)
		assertUserEffects("denied-billing", tenantID, 0)
		for _, table := range []string{"billing_accounts", "tenant_billing_assignments"} {
			var count int
			Expect(observer.QueryRow(ctx, "select count(*) from "+table).Scan(&count)).To(Succeed())
			Expect(count).To(BeZero())
		}
	})

	Describe("billing Update prehandler precedence", func() {
		const accountID = "request-account"
		const replacementID = "replacement-account"
		stableName := func(id string) string { return fmt.Sprintf("ba-%x", sha256.Sum256([]byte(id)))[:63] }
		accountName := func() string { return stableName(accountID) }
		var fake *billingfake.Fake
		var client *grpc.ClientConn
		BeforeEach(func() {
			// Commit all setup before transport; it must be visible to its own transaction.
			setup := auth.ContextWithSubject(database.TxManagerIntoContext(ctx, manager), &auth.Subject{User: "fixture", Tenants: auth.AllTenants})
			_, err := database.WithNewTx(setup, func(c context.Context) (struct{}, error) {
				accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).SetTenancyLogic(realTenancy).Build()
				if err != nil {
					return struct{}{}, err
				}
				for _, id := range []string{accountID, replacementID} {
					_, err = accounts.Create().SetObject(privatev1.BillingAccount_builder{Id: id,
						Metadata: privatev1.Metadata_builder{Name: stableName(id), Tenant: auth.SystemTenant, Creator: "system"}.Build(),
						Spec:     &privatev1.BillingAccountSpec{}, Status: privatev1.BillingAccountStatus_builder{
							ProviderKey: billingfake.Key, ProviderAccountReference: id,
							State: privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE, StateObservationTimestamp: timestamppb.Now(),
						}.Build(),
					}.Build()).Do(c)
					if err != nil {
						return struct{}{}, err
					}
				}
				assignments, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().SetLogger(logger).SetTenancyLogic(realTenancy).Build()
				if err != nil {
					return struct{}{}, err
				}
				for _, historical := range []bool{true, false} {
					id := "current"
					state := privatev1.TenantBillingAssignmentStatus_builder{
						ConnectionState:        privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED,
						EffectiveFromTimestamp: timestamppb.New(time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)),
					}.Build()
					if historical {
						id = "historical"
						state.SetEffectiveToTimestamp(timestamppb.New(time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)))
					}
					_, err = assignments.Create().SetObject(privatev1.TenantBillingAssignment_builder{Id: id,
						Metadata: privatev1.Metadata_builder{Name: id, Tenant: foreignTenant, Creator: "fixture",
							Annotations: map[string]string{"osac.openshift.io/tenant": foreignTenant}}.Build(),
						Spec: privatev1.TenantBillingAssignmentSpec_builder{
							BillingAccount: privatev1.BillingAccountReference_builder{Id: accountID, Name: accountName()}.Build()}.Build(), Status: state,
					}.Build()).Do(c)
					if err != nil {
						return struct{}{}, err
					}
				}
				return struct{}{}, nil
			})
			Expect(err).ToNot(HaveOccurred())
			fake = billingfake.New(billingfake.Scenario{Accounts: []billingfake.AccountSpec{
				{ID: accountID, ExternalID: "provider-token", State: billing.AccountActive},
				{ID: replacementID, ExternalID: "replacement-token", State: billing.AccountActive},
			}})
			client = newClient(fake.Provider())
		})
		update := func(identity context.Context, id, tenant, account, name string, mask *fieldmaskpb.FieldMask) error {
			GinkgoHelper()
			_, err := privatev1.NewTenantBillingAssignmentsClient(client).Update(identity, privatev1.TenantBillingAssignmentsUpdateRequest_builder{
				Object: privatev1.TenantBillingAssignment_builder{Id: id,
					Metadata: privatev1.Metadata_builder{Tenant: tenant}.Build(),
					Spec: privatev1.TenantBillingAssignmentSpec_builder{
						BillingAccount: privatev1.BillingAccountReference_builder{Id: account, Name: name}.Build(),
					}.Build()}.Build(), UpdateMask: mask,
			}.Build())
			return err
		}
		create := func(identity context.Context, name, tenant, account, accountName string) error {
			GinkgoHelper()
			_, err := privatev1.NewTenantBillingAssignmentsClient(client).Create(identity, privatev1.TenantBillingAssignmentsCreateRequest_builder{
				Object: privatev1.TenantBillingAssignment_builder{
					Metadata: privatev1.Metadata_builder{Name: name, Tenant: tenant}.Build(),
					Spec: privatev1.TenantBillingAssignmentSpec_builder{
						BillingAccount: privatev1.BillingAccountReference_builder{Id: account, Name: accountName}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
			return err
		}
		It("denies non-admins before references and characterizes admin validation before stored-target handling", func() {
			for _, id := range []string{"missing", "current", "historical"} {
				err := update(caller("tenant-admin", false), id, foreignTenant, "missing-account", "contradictory-name", nil)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			}
			admin := caller("billing-admin", true)
			err := update(admin, "missing", foreignTenant, accountID, accountName(), nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
			for _, id := range []string{"missing", "current", "historical"} {
				err = update(admin, id, foreignTenant, "missing-account", "", nil)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))
				err = update(admin, id, foreignTenant, "missing-account", "",
					&fieldmaskpb.FieldMask{Paths: []string{"spec.billing_account"}})
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))
				err = update(admin, id, foreignTenant, accountID, "contradictory-name", nil)
				Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
				Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))
				Expect(grpcstatus.Convert(err).Details()).ToNot(BeEmpty())
			}
			err = update(admin, "missing", foreignTenant, accountID, accountName(), &fieldmaskpb.FieldMask{Paths: []string{"spec..billing_account"}})
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("non-canonical")))
			err = update(admin, "historical", foreignTenant, accountID, accountName(), nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			err = update(admin, "current", tenantID, accountID, accountName(), nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			// These zero-effect assertions run before the authorized update.
			assertUserEffects("service-account-osac-admin", auth.SystemTenant, 0)
			assertUserEffects("tenant-admin", tenantID, 0)
			err = update(admin, "current", foreignTenant, accountID, accountName(), &fieldmaskpb.FieldMask{})
			Expect(err).ToNot(HaveOccurred())
			Expect(fake.Calls()).To(BeEmpty())
			// Valid references reach provider revalidation.
			err = update(caller("billing-admin", true), "current", foreignTenant, accountID, accountName(), nil)
			Expect(err).ToNot(HaveOccurred())
			Expect(fake.Count("GetAccount")).To(Equal(1))
			var intervals int
			Expect(observer.QueryRow(ctx, `select count(*) from tenant_billing_assignments`).Scan(&intervals)).To(Succeed())
			Expect(intervals).To(Equal(2), "same-account revalidation does not create history")
		})

		It("keeps validating a selected billing account on Create and Update", func() {
			err := update(caller("billing-admin", true), "current", foreignTenant,
				"missing-account", "", &fieldmaskpb.FieldMask{Paths: []string{"spec.billing_account"}})
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))

			err = create(caller("billing-admin", true), "missing-account-create",
				foreignTenant, "missing-account", "")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))
			Expect(fake.Calls()).To(BeEmpty())
		})

		It("reports BILLING_NOT_CONFIGURED before resolving an unknown billing account", func() {
			client = newClient(billing.NewProvider("", nil, nil))
			// Non-admins are still denied before billing availability.
			denied := update(caller("tenant-admin", false), "current", foreignTenant,
				"missing-account", "", nil)
			Expect(grpcstatus.Code(denied)).To(Equal(grpccodes.PermissionDenied))

			err := update(caller("billing-admin", true), "current", foreignTenant,
				"missing-account", "stale-account", nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(fmt.Sprint(grpcstatus.Convert(err).Details())).To(ContainSubstring("BILLING_NOT_CONFIGURED"))

			err = create(caller("billing-admin", true), "disabled", foreignTenant,
				"missing-account", "stale-account")
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.FailedPrecondition))
			Expect(fmt.Sprint(grpcstatus.Convert(err).Details())).To(ContainSubstring("BILLING_NOT_CONFIGURED"))
			var accounts, intervals int
			Expect(observer.QueryRow(ctx, `select count(*) from billing_accounts`).Scan(&accounts)).To(Succeed())
			Expect(accounts).To(Equal(2))
			Expect(observer.QueryRow(ctx, `select count(*) from tenant_billing_assignments`).Scan(&intervals)).To(Succeed())
			Expect(intervals).To(Equal(2))
		})

		It("keeps reference validation before a configured but unusable provider", func() {
			client = newClient(billing.NewProvider(billing.KeyM360, nil, fmt.Errorf("unreadable credential")))
			err := update(caller("billing-admin", true), "current", foreignTenant,
				"missing-account", "", nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.InvalidArgument))
			Expect(err).To(MatchError(ContainSubstring("object.spec.billing_account")))
		})

		It("rolls back assignment effects on provider failure through the private API", func() {
			failed := billingfake.New(billingfake.Scenario{Failures: map[string]billingfake.Failure{
				"GetAccount": {Reason: billing.ReasonUnavailable, Retryable: true},
			}})
			client = newClient(failed.Provider())
			err := update(caller("billing-admin", true), "current", foreignTenant, replacementID, stableName(replacementID), nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Unavailable))
			Expect(failed.Count("GetAccount")).To(Equal(1))
			// Check the original row itself, independently of the counts below: a provider failure must
			// not close the current interval and merely fail to open its replacement.
			var open bool
			Expect(observer.QueryRow(ctx,
				`select data->'status'->>'effective_to_timestamp' is null from tenant_billing_assignments where id = 'current'`).Scan(&open)).To(Succeed())
			Expect(open).To(BeTrue(), "the original interval must remain open after provider failure")
			var intervals, tokens int
			Expect(observer.QueryRow(ctx, `select count(*) from tenant_billing_assignments`).Scan(&intervals)).To(Succeed())
			Expect(intervals).To(Equal(2))
			Expect(observer.QueryRow(ctx, `select count(*) from billing_accounts where data->'status'->>'external_billing_account_id' is not null`).Scan(&tokens)).To(Succeed())
			Expect(tokens).To(BeZero())
		})

		It("returns sanitized Internal for a deferred outer commit failure without token or history partial commits", func() {
			_, err := observer.Exec(ctx, `create function reject_assignment_commit() returns trigger language plpgsql as $$
				begin raise exception 'private deferred constraint details'; end $$;
				create constraint trigger reject_assignment_commit after insert on tenant_billing_assignments
				deferrable initially deferred for each row execute function reject_assignment_commit()`)
			Expect(err).ToNot(HaveOccurred())
			err = update(caller("billing-admin", true), "current", foreignTenant, replacementID, stableName(replacementID), nil)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.Internal))
			Expect(grpcstatus.Convert(err).Message()).To(Equal("failed to end transaction"))
			var intervals, tokens int
			var current bool
			Expect(observer.QueryRow(ctx, `select count(*) from tenant_billing_assignments`).Scan(&intervals)).To(Succeed())
			Expect(intervals).To(Equal(2))
			Expect(observer.QueryRow(ctx, `select data->'status'->>'effective_to_timestamp' is null from tenant_billing_assignments where id = 'current'`).Scan(&current)).To(Succeed())
			Expect(current).To(BeTrue())
			Expect(observer.QueryRow(ctx, `select count(*) from billing_accounts where data->'status'->>'external_billing_account_id' is not null`).Scan(&tokens)).To(Succeed())
			Expect(tokens).To(BeZero())
			Expect(fake.Count("GetAccount")).To(Equal(1), "the request reached the provider before the failed commit")
			assertUserEffects("service-account-osac-admin", auth.SystemTenant, 0)
			// Removing only the deferred fault lets the same production chain commit.
			_, err = observer.Exec(ctx, `drop trigger reject_assignment_commit on tenant_billing_assignments`)
			Expect(err).ToNot(HaveOccurred())
			Expect(update(caller("billing-admin", true), "current", foreignTenant, replacementID, stableName(replacementID), nil)).To(Succeed())
			Expect(observer.QueryRow(ctx, `select count(*) from tenant_billing_assignments`).Scan(&intervals)).To(Succeed())
			Expect(intervals).To(Equal(3))
		})
	})
})

// discoverFilterOracleCases walks the public/private proto registries, pairs every public/private message by
// name, and for each pair with a public List RPC computes the private-only field paths. This makes the resulting
// test cases self-updating: a resource added in the future is automatically covered with no changes to this file.
func discoverFilterOracleCases() []filterOracleCase {
	type pair struct {
		public  protoreflect.MessageDescriptor
		private protoreflect.MessageDescriptor
	}
	pairs := map[string]*pair{}
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		pkg := string(fd.Package())
		if pkg != packages.PublicV1 && pkg != packages.PrivateV1 {
			return true
		}
		msgs := fd.Messages()
		for i := range msgs.Len() {
			md := msgs.Get(i)
			name := string(md.Name())
			p, ok := pairs[name]
			if !ok {
				p = &pair{}
				pairs[name] = p
			}
			if pkg == packages.PublicV1 {
				p.public = md
			} else {
				p.private = md
			}
		}
		return true
	})

	var cases []filterOracleCase
	for name, p := range pairs {
		if resourcesExcludedFromDiscovery[name] {
			continue
		}
		if p.public == nil || p.private == nil {
			continue
		}
		paths := findPrivateOnlyPaths(p.private, p.public, "", map[protoreflect.FullName]bool{})
		if len(paths) == 0 {
			continue
		}
		methodPath, requestDesc, responseDesc, filterField, found := findPublicListMethod(p.public)
		if !found {
			continue
		}
		for _, path := range paths {
			cases = append(cases, filterOracleCase{
				resourceName: name,
				fieldPath:    path,
				methodPath:   methodPath,
				requestDesc:  requestDesc,
				responseDesc: responseDesc,
				filterField:  filterField,
			})
		}
	}
	// pairs is built by ranging over a map, so cases would otherwise come out in a different order on every run.
	sort.Slice(cases, func(i, j int) bool {
		if cases[i].resourceName != cases[j].resourceName {
			return cases[i].resourceName < cases[j].resourceName
		}
		return cases[i].fieldPath < cases[j].fieldPath
	})
	return cases
}

// findPrivateOnlyPaths recursively compares privateDesc's fields against publicDesc's fields by name. A field
// present on privateDesc but absent from publicDesc is a private-only path. When a field is present on both and
// both sides describe it as a singular (non-repeated, non-map) message, the comparison recurses into it, so a
// divergence nested under a shared submessage (e.g. spec.host_label_selector) is found as well as top-level ones.
func findPrivateOnlyPaths(privateDesc, publicDesc protoreflect.MessageDescriptor, prefix string,
	visited map[protoreflect.FullName]bool) []string {
	if visited[privateDesc.FullName()] {
		return nil
	}
	visited[privateDesc.FullName()] = true
	defer delete(visited, privateDesc.FullName())

	var paths []string
	privateFields := privateDesc.Fields()
	for i := range privateFields.Len() {
		privateField := privateFields.Get(i)
		fieldPath := prefix + string(privateField.Name())
		publicField := publicDesc.Fields().ByName(privateField.Name())
		if publicField == nil {
			paths = append(paths, fieldPath)
			continue
		}
		if isSingularMessage(privateField) && isSingularMessage(publicField) {
			paths = append(paths, findPrivateOnlyPaths(
				privateField.Message(), publicField.Message(), fieldPath+".", visited,
			)...)
		}
	}
	return paths
}

func isSingularMessage(field protoreflect.FieldDescriptor) bool {
	return field.Kind() == protoreflect.MessageKind && !field.IsMap() && !field.IsList()
}

// findPublicListMethod finds the service in osac.public.v1 whose List method's output has an 'items' field whose
// element type is publicDesc. Matching by the items element type (rather than constructing a method path from the
// message name) is required because pluralization isn't uniform — for example NetworkClass's service is
// NetworkClasses, not NetworkClasss.
func findPublicListMethod(publicDesc protoreflect.MessageDescriptor) (methodPath string,
	requestDesc, responseDesc protoreflect.MessageDescriptor, filterField protoreflect.FieldDescriptor, found bool) {
	protoregistry.GlobalFiles.RangeFiles(func(fd protoreflect.FileDescriptor) bool {
		if string(fd.Package()) != packages.PublicV1 {
			return true
		}
		services := fd.Services()
		for i := range services.Len() {
			service := services.Get(i)
			listMethod := service.Methods().ByName("List")
			if listMethod == nil {
				continue
			}
			output := listMethod.Output()
			itemsField := output.Fields().ByName("items")
			if itemsField == nil || !itemsField.IsList() || itemsField.Kind() != protoreflect.MessageKind {
				continue
			}
			if itemsField.Message().FullName() != publicDesc.FullName() {
				continue
			}
			input := listMethod.Input()
			filter := input.Fields().ByName("filter")
			if filter == nil {
				continue
			}
			methodPath = fmt.Sprintf("/%s/%s", listMethod.FullName().Parent(), listMethod.Name())
			requestDesc = input
			responseDesc = output
			filterField = filter
			found = true
			return false
		}
		return true
	})
	return
}

// newMessage creates a new, empty instance of the message type described by desc.
func newMessage(desc protoreflect.MessageDescriptor) proto.Message {
	messageType, err := protoregistry.GlobalTypes.FindMessageByName(desc.FullName())
	Expect(err).ToNot(HaveOccurred())
	return messageType.New().Interface()
}

var _ = Describe("Resource server filter oracle", func() {
	cases := discoverFilterOracleCases()
	auditListContext := func() context.Context {
		return auth.ContextWithSubject(ctx, &auth.Subject{User: "filter-oracle-admin", PlatformScoped: true})
	}
	// No silent caps: if discovery ever finds nothing, that's worth knowing about explicitly rather than the
	// suite quietly passing with zero assertions of the property it exists to check.
	It("Discovers at least one private-only field to test", func() {
		Expect(cases).ToNot(BeEmpty())
	})

	for _, testCase := range cases {
		It(fmt.Sprintf("Rejects a filter referencing the private-only field %q on %s", testCase.fieldPath, testCase.resourceName),
			func(ctx context.Context) {
				request := newMessage(testCase.requestDesc)
				filterExpr := fmt.Sprintf("this.%s != this.%s", testCase.fieldPath, testCase.fieldPath)
				request.ProtoReflect().Set(testCase.filterField, protoreflect.ValueOfString(filterExpr))
				response := newMessage(testCase.responseDesc)

				callCtx := ctx
				if strings.HasPrefix(testCase.methodPath, "/osac.public.v1.AuditRecords/") {
					callCtx = auditListContext()
				}
				err := conn.Invoke(callCtx, testCase.methodPath, request, response)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.InvalidArgument))
			},
		)
	}

	// Positive control, one per resource (not per discovered field): confirms that List's InvalidArgument rejection
	// above genuinely comes from the private-only field reference, not from every filter being rejected regardless
	// of content — which the rejection-only assertions above couldn't distinguish on their own. Every OSAC public
	// object is required to have an 'id' field (enforced by the OSAC_OBJECT_SHAPE buf lint rule), so this asserts
	// that precondition explicitly rather than letting a hypothetical future violation surface as a confusing
	// InvalidArgument that reads like a filter-oracle regression.
	for _, testCase := range dedupeByResource(cases) {
		It(fmt.Sprintf("Accepts a valid filter referencing only public fields on %s", testCase.resourceName),
			func(ctx context.Context) {
				itemDesc := testCase.responseDesc.Fields().ByName("items").Message()
				Expect(itemDesc.Fields().ByName("id")).ToNot(BeNil(),
					fmt.Sprintf("%s is expected to have an 'id' field per OSAC_OBJECT_SHAPE", itemDesc.FullName()))

				request := newMessage(testCase.requestDesc)
				request.ProtoReflect().Set(testCase.filterField, protoreflect.ValueOfString("this.id != this.id"))
				response := newMessage(testCase.responseDesc)

				callCtx := ctx
				if strings.HasPrefix(testCase.methodPath, "/osac.public.v1.AuditRecords/") {
					callCtx = auditListContext()
				}
				err := conn.Invoke(callCtx, testCase.methodPath, request, response)
				Expect(err).ToNot(HaveOccurred())
			},
		)
	}
})

// dedupeByResource returns one case per distinct resourceName, since every case for the same resource shares the
// same methodPath/requestDesc/responseDesc/filterField and a positive control only needs to run once per resource.
func dedupeByResource(cases []filterOracleCase) []filterOracleCase {
	seen := map[string]bool{}
	var result []filterOracleCase
	for _, c := range cases {
		if seen[c.resourceName] {
			continue
		}
		seen[c.resourceName] = true
		result = append(result, c)
	}
	return result
}

var _ = Describe("Documents public reads", func() {
	It("delegates List and Get to the owner-aware server", func(ctx context.Context) {
		listResponse := &publicv1.DocumentsListResponse{}
		err := conn.Invoke(
			ctx,
			"/osac.public.v1.Documents/List",
			&publicv1.DocumentsListRequest{},
			listResponse,
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(listResponse.GetItems()).To(BeEmpty())

		err = conn.Invoke(
			ctx,
			"/osac.public.v1.Documents/Get",
			&publicv1.DocumentsGetRequest{Id: "missing-document"},
			&publicv1.DocumentsGetResponse{},
		)
		Expect(grpcstatus.Code(err)).To(Equal(grpccodes.NotFound))
	})
})

// registerWithFlags creates a gRPC server, registers resource servers with the given service flags,
// and returns the registered service names via GetServiceInfo.
func registerWithFlags(svcFlags *services.Flags) (map[string]grpc.ServiceInfo, *ResourceServers, error) {
	srv := grpc.NewServer()
	rs, err := RegisterResourceServers(ctx, srv, ResourceServerDeps{
		Logger:                  logger,
		PrivateAttributionLogic: attribution,
		PublicAttributionLogic:  attribution,
		TenancyLogic:            tenancy,
		AuthorizationEvaluator:  documentEvaluator,
		MetricsRegisterer:       prometheus.NewRegistry(),
		HubScheme:               hubScheme,
		SecretStore:             vault.NewMockSecretStore(ctrl),
		TierResolver:            tierResolver,
		PrivateUsersServer:      nil,
		Services:                svcFlags,
		NetworkingSettings:      servers.DefaultNetworkingSettings(),
	})
	if err != nil {
		return nil, nil, err
	}
	return srv.GetServiceInfo(), rs, nil
}

var _ = Describe("Conditional service registration", func() {
	// CaaS service names (both public and private)
	caasServices := []string{
		"osac.public.v1.ClusterTemplates",
		"osac.public.v1.AddOnOperators",
		"osac.public.v1.ClusterCatalogItems",
		"osac.public.v1.Clusters",
		"osac.public.v1.ClusterVersions",
		"osac.private.v1.ClusterTemplates",
		"osac.private.v1.AddOnOperators",
		"osac.private.v1.ClusterCatalogItems",
		"osac.private.v1.Clusters",
		"osac.private.v1.ClusterVersions",
	}

	// VMaaS service names
	vmaasServices := []string{
		"osac.public.v1.ComputeInstanceTemplates",
		"osac.public.v1.ComputeInstanceCatalogItems",
		"osac.public.v1.ComputeInstances",
		"osac.public.v1.DiskImages",
		"osac.public.v1.InstanceTypes",
		"osac.private.v1.ComputeInstanceTemplates",
		"osac.private.v1.ComputeInstanceCatalogItems",
		"osac.private.v1.ComputeInstances",
		"osac.private.v1.DiskImages",
		"osac.private.v1.InstanceTypes",
		"osac.private.v1.Volumes",
	}

	// BMaaS service names
	bmaasServices := []string{
		"osac.public.v1.BareMetalInstanceTemplates",
		"osac.public.v1.BareMetalInstanceCatalogItems",
		"osac.public.v1.BareMetalInstances",
		"osac.public.v1.BareMetalInstanceTypes",
		"osac.private.v1.BareMetalInstanceTemplates",
		"osac.private.v1.BareMetalInstanceCatalogItems",
		"osac.private.v1.BareMetalInstances",
		"osac.private.v1.BareMetalInstanceTypes",
	}

	// Shared infrastructure services (always registered regardless of flags)
	sharedServices := []string{
		"osac.public.v1.VirtualNetworks",
		"osac.public.v1.Subnets",
		"osac.public.v1.SecurityGroups",
		"osac.public.v1.Roles",
		"osac.public.v1.RoleBindings",
		"osac.public.v1.ServiceAccounts",
		"osac.public.v1.Notifications",
		"osac.public.v1.NotificationSubscriptions",
		"osac.public.v1.NotificationSubscriptionDeliveries",
		"osac.public.v1.ProjectMemberships",
		"osac.public.v1.ExternalIPPools",
		"osac.public.v1.ExternalIPs",
		"osac.public.v1.ExternalIPAttachments",
		"osac.public.v1.NATGateways",
		"osac.public.v1.Tenants",
		"osac.public.v1.IdentityProviders",
		"osac.public.v1.Projects",
		"osac.public.v1.Users",
		"osac.public.v1.Secrets",
		"osac.public.v1.StorageTiers",
		"osac.public.v1.Documents",
		"osac.private.v1.Hubs",
		"osac.private.v1.VirtualNetworks",
		"osac.private.v1.Subnets",
		"osac.private.v1.SecurityGroups",
		"osac.private.v1.NetworkClasses",
		"osac.private.v1.Roles",
		"osac.private.v1.RoleBindings",
		"osac.private.v1.ServiceAccounts",
		"osac.private.v1.Notifications",
		"osac.private.v1.NotificationSubscriptions",
		"osac.private.v1.NotificationSubscriptionDeliveries",
		"osac.private.v1.ProjectMemberships",
		"osac.private.v1.ExternalIPPools",
		"osac.private.v1.ExternalIPs",
		"osac.private.v1.ExternalIPAttachments",
		"osac.private.v1.NATGateways",
		"osac.private.v1.Tenants",
		"osac.private.v1.IdentityProviders",
		"osac.private.v1.Projects",
		"osac.private.v1.Users",
		"osac.private.v1.StorageBackends",
		"osac.private.v1.Secrets",
		"osac.private.v1.StorageTiers",
		"osac.private.v1.Documents",
		"osac.public.v1.QuotaLimits",
		"osac.public.v1.QuotaThresholds",
		"osac.public.v1.QuotaLimitRequests",
		"osac.public.v1.QuotaUsage",
		"osac.public.v1.QuotaDefaultLimits",
		"osac.private.v1.QuotaLimits",
		"osac.private.v1.QuotaThresholds",
		"osac.private.v1.QuotaLimitRequests",
		"osac.private.v1.QuotaUsage",
		"osac.private.v1.QuotaDefaultLimits",
	}

	It("registers all services when all flags are enabled", func() {
		info, _, err := registerWithFlags(&services.Flags{CaaS: true, VMaaS: true, BMaaS: true, MaaS: true})
		Expect(err).ToNot(HaveOccurred())

		for _, svc := range append(append(append(caasServices, vmaasServices...), bmaasServices...), sharedServices...) {
			Expect(info).To(HaveKey(svc), "expected service %s to be registered", svc)
		}
	})

	It("excludes BMaaS services when BMaaS is disabled", func() {
		info, _, err := registerWithFlags(&services.Flags{CaaS: true, VMaaS: true, BMaaS: false, MaaS: false})
		Expect(err).ToNot(HaveOccurred())

		for _, svc := range bmaasServices {
			Expect(info).ToNot(HaveKey(svc), "expected BMaaS service %s to NOT be registered", svc)
		}
		for _, svc := range caasServices {
			Expect(info).To(HaveKey(svc), "expected CaaS service %s to be registered", svc)
		}
		for _, svc := range vmaasServices {
			Expect(info).To(HaveKey(svc), "expected VMaaS service %s to be registered", svc)
		}
	})

	It("excludes CaaS and BMaaS services when only VMaaS is enabled", func() {
		info, _, err := registerWithFlags(&services.Flags{CaaS: false, VMaaS: true, BMaaS: false, MaaS: false})
		Expect(err).ToNot(HaveOccurred())

		for _, svc := range caasServices {
			Expect(info).ToNot(HaveKey(svc), "expected CaaS service %s to NOT be registered", svc)
		}
		for _, svc := range bmaasServices {
			Expect(info).ToNot(HaveKey(svc), "expected BMaaS service %s to NOT be registered", svc)
		}
		for _, svc := range vmaasServices {
			Expect(info).To(HaveKey(svc), "expected VMaaS service %s to be registered", svc)
		}
	})

	It("registers DiskImages when only BMaaS is enabled", func() {
		info, _, err := registerWithFlags(&services.Flags{CaaS: false, VMaaS: false, BMaaS: true, MaaS: false})
		Expect(err).ToNot(HaveOccurred())

		Expect(info).To(HaveKey("osac.public.v1.DiskImages"))
		Expect(info).To(HaveKey("osac.private.v1.DiskImages"))
	})

	It("always registers shared infrastructure regardless of flags", func() {
		info, _, err := registerWithFlags(&services.Flags{CaaS: false, VMaaS: false, BMaaS: false, MaaS: false})
		Expect(err).ToNot(HaveOccurred())

		for _, svc := range sharedServices {
			Expect(info).To(HaveKey(svc), "expected shared service %s to always be registered", svc)
		}
	})

	It("returns nil PrivateComputeInstancesServer when VMaaS is disabled", func() {
		_, rs, err := registerWithFlags(&services.Flags{CaaS: true, VMaaS: false, BMaaS: true, MaaS: false})
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.PrivateComputeInstancesServer).To(BeNil())
	})

	It("returns non-nil PrivateComputeInstancesServer when VMaaS is enabled", func() {
		_, rs, err := registerWithFlags(&services.Flags{CaaS: true, VMaaS: true, BMaaS: false, MaaS: false})
		Expect(err).ToNot(HaveOccurred())
		Expect(rs.PrivateComputeInstancesServer).ToNot(BeNil())
	})
})
