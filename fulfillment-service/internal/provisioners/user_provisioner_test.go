/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package provisioners

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/logging"
	"github.com/osac-project/osac/fulfillment-service/internal/servers"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func TestUserProvisioner(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "User Provisioner Suite")
}

var (
	ctx         context.Context
	ctrl        *gomock.Controller
	logger      *slog.Logger
	usersServer *MockUsersServer
	prov        *UserProvisioner
)

// usersServerAdapter satisfies privatev1.UsersServer's unexported
// mustEmbedUnimplementedUsersServer method, which mockgen's reflect mode
// can't generate for a type outside the proto package. Only the methods
// UserProvisioner actually calls are forwarded to the mock; the rest fall
// back to UnimplementedUsersServer's stubs.
type usersServerAdapter struct {
	privatev1.UnimplementedUsersServer
	mock *MockUsersServer
}

func (a usersServerAdapter) List(ctx context.Context,
	req *privatev1.UsersListRequest) (*privatev1.UsersListResponse, error) {
	return a.mock.List(ctx, req)
}

func (a usersServerAdapter) Create(ctx context.Context,
	req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
	return a.mock.Create(ctx, req)
}

var _ = BeforeSuite(func() {
	var err error

	// Create the mock controller:
	ctrl = gomock.NewController(GinkgoT())
	DeferCleanup(ctrl.Finish)

	// Create logger:
	logger, err = logging.NewLogger().
		SetLevel(slog.LevelDebug.String()).
		SetWriter(GinkgoWriter).
		Build()
	Expect(err).ToNot(HaveOccurred())
})

var _ = Describe("UserProvisioner", func() {
	setupMocks := func() {
		var err error

		// Create a context with a mock transaction:
		mockTx := database.NewMockTx(ctrl)
		mockTx.EXPECT().Savepoint(gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, fn func(context.Context) error) error {
				return fn(ctx)
			},
		).AnyTimes()
		ctx = database.TxIntoContext(context.Background(), mockTx)

		// Create mock users server:
		usersServer = NewMockUsersServer(ctrl)

		// Create provisioner:
		prov, err = NewUserProvisioner().
			SetLogger(logger).
			SetUsersServer(usersServerAdapter{mock: usersServer}).
			Build()
		Expect(err).ToNot(HaveOccurred())
	}

	Describe("Builder validation", func() {
		BeforeEach(setupMocks)

		It("Requires users server", func() {
			_, err := NewUserProvisioner().
				SetLogger(logger).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("users server is mandatory"))
		})

		It("Builds successfully with all required parameters", func() {
			p, err := NewUserProvisioner().
				SetLogger(logger).
				SetUsersServer(usersServerAdapter{mock: usersServer}).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(p).ToNot(BeNil())
		})
	})

	Describe("Provision", func() {
		BeforeEach(setupMocks)

		It("Creates a new user with all fields populated", func() {
			claims := jwt.MapClaims{
				"email": "alice@example.com",
			}

			// Mock List to return no existing users
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "alice", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify the created user had correct fields:
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("alice"))
			Expect(user.GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			Expect(user.GetSpec().GetUsername()).To(Equal("alice"))
			Expect(user.GetSpec().GetEmail()).To(Equal("alice@example.com"))
			Expect(user.GetSpec().GetEnabled()).To(BeTrue())
		})

		It("Creates a user with minimal claims", func() {
			claims := jwt.MapClaims{}

			// Mock List to return no existing users
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "bob", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify the created user had correct fields:
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("bob"))
			Expect(user.GetMetadata().GetTenant()).To(Equal(auth.SystemTenant))
			Expect(user.GetSpec().GetUsername()).To(Equal("bob"))
			Expect(user.GetSpec().GetEmail()).To(Equal(""))
			Expect(user.GetSpec().GetEnabled()).To(BeTrue())
		})

		It("Does not create duplicate user if user already exists", func() {
			claims := jwt.MapClaims{
				"email": "eve@example.com",
			}

			// Mock List to return an existing user
			existingUser := privatev1.User_builder{
				Metadata: privatev1.Metadata_builder{Name: "eve"}.Build(),
				Spec:     privatev1.UserSpec_builder{Username: "eve"}.Build(),
			}.Build()
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{
					Size:  1,
					Items: []*privatev1.User{existingUser},
				}, nil)

			// Create should not be called since user already exists
			err := prov.Provision(ctx, "eve", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Handles email claim as non-string gracefully", func() {
			claims := jwt.MapClaims{
				"email": 12345, // Number instead of string
			}

			// Mock List to return no existing users
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "harry", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify email defaults to empty string for non-string
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetSpec().GetEmail()).To(Equal(""))
		})

		It("Handles AlreadyExists error during concurrent creation", func() {
			claims := jwt.MapClaims{
				"email": "concurrent@example.com",
			}

			// Mock List to return no users (race window)
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			// Mock Create to return AlreadyExists (another request won the race)
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				Return(nil, status.Error(codes.AlreadyExists, "user already exists"))

			// Should not return error (treat race condition as success)
			err := prov.Provision(ctx, "concurrent", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())
		})

		It("Sanitizes username for DNS-1123 compliance in metadata.name", func() {
			claims := jwt.MapClaims{
				"email": "service@example.com",
			}

			// Mock List to return no existing users
			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			// Mock Create to succeed
			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "service_account", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			// Verify metadata.name has underscores replaced with hyphens
			Expect(capturedRequest).ToNot(BeNil())
			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("service-account"))
			// But spec.username preserves the original
			Expect(user.GetSpec().GetUsername()).To(Equal("service_account"))
		})

		It("Converts uppercase to lowercase in metadata.name", func() {
			claims := jwt.MapClaims{}

			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "John.Doe", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("john-doe"))
			Expect(user.GetSpec().GetUsername()).To(Equal("John.Doe"))
		})

		It("Removes leading and trailing hyphens from metadata.name", func() {
			claims := jwt.MapClaims{}

			usersServer.EXPECT().
				List(gomock.Any(), gomock.Any()).
				Return(&privatev1.UsersListResponse{Size: 0}, nil)

			var capturedRequest *privatev1.UsersCreateRequest
			usersServer.EXPECT().
				Create(gomock.Any(), gomock.Any()).
				DoAndReturn(func(_ context.Context, req *privatev1.UsersCreateRequest) (*privatev1.UsersCreateResponse, error) {
					capturedRequest = req
					return &privatev1.UsersCreateResponse{Object: req.GetObject()}, nil
				})

			err := prov.Provision(ctx, "_user@domain_", auth.SystemTenant, claims)
			Expect(err).ToNot(HaveOccurred())

			user := capturedRequest.GetObject()
			Expect(user.GetMetadata().GetName()).To(Equal("user-domain"))
			Expect(user.GetSpec().GetUsername()).To(Equal("_user@domain_"))
		})

	})

	Describe("Bootstrap cloud provider admin provisioning", Ordered, func() {
		const broker = "https://keycloak.example.test/realms/osac"
		const username = "bootstrap-admin"
		const keycloakID = "keycloak-admin"

		var (
			container   *database.Container
			observer    *pgx.Conn
			manager     database.TxManager
			provisioner *UserProvisioner
		)

		BeforeAll(func(ctx SpecContext) {
			var err error
			container, err = database.NewContainer().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func(ctx SpecContext) { Expect(container.Stop(ctx)).To(Succeed()) })
			Expect(container.Start(ctx)).To(Succeed())
		}, NodeTimeout(2*time.Minute))

		BeforeEach(func(ctx SpecContext) {
			db, err := container.NewInstance().Build()
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(db.Close)
			pool, err := db.Pool(ctx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(pool.Close)
			observer, err = db.Connection(ctx)
			Expect(err).ToNot(HaveOccurred())
			DeferCleanup(func(ctx SpecContext) { Expect(observer.Close(ctx)).To(Succeed()) })
			manager, err = database.NewTxManager().SetLogger(logger).SetPool(pool).Build()
			Expect(err).ToNot(HaveOccurred())

			tenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			attribution, err := auth.NewSystemAttributionLogic().SetLogger(logger).Build()
			Expect(err).ToNot(HaveOccurred())
			users, err := servers.NewPrivateUsersServer().SetLogger(logger).
				SetTenancyLogic(tenancy).SetAttributionLogic(attribution).Build()
			Expect(err).ToNot(HaveOccurred())
			permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
			Expect(err).ToNot(HaveOccurred())
			bindings, err := servers.NewPrivateRoleBindingsServer().SetLogger(logger).
				SetTenancyLogic(tenancy).SetAttributionLogic(attribution).SetPermissionCatalog(permissionCatalog).Build()
			Expect(err).ToNot(HaveOccurred())
			provisioner, err = NewUserProvisioner().SetLogger(logger).SetUsersServer(users).
				SetBootstrapAdmin(broker, bindings).Build()
			Expect(err).ToNot(HaveOccurred())
		})

		// Invoke the provisioner with the subject and token normally supplied by the interceptors.
		provision := func(ctx context.Context, bootstrapAdmin bool) error {
			claims := jwt.MapClaims{
				"preferred_username": username, "iss": broker, "sub": keycloakID,
				"aud": auth.Audience,
			}
			if bootstrapAdmin {
				claims["groups"] = []any{"admins"}
			}
			ctx = auth.ContextWithToken(ctx, &jwt.Token{Claims: claims})
			ctx = auth.ContextWithAuthenticationMethod(auth.ContextWithSubject(ctx, &auth.Subject{
				User: username, Tenant: auth.SystemTenant, Tenants: auth.AllTenants,
			}), "jwt")
			return provisioner.Provision(ctx, username, auth.SystemTenant, claims)
		}

		assertBinding := func(ctx context.Context) {
			GinkgoHelper()
			var userID string
			var bindingCreated bool
			Expect(observer.QueryRow(ctx, `
				select id, coalesce((data #>> '{status,cloud_provider_admin_binding_created}')::boolean, false)
				from users where name = $1 and tenant = 'system'`, username).Scan(&userID, &bindingCreated)).To(Succeed())
			Expect(bindingCreated).To(BeTrue())

			var roleID, roleTenant, boundUserID string
			Expect(observer.QueryRow(ctx, `
				select data #>> '{spec,role,id}', data #>> '{spec,role,tenant}', data #>> '{spec,users,0,id}'
				from role_bindings where name = $1 and tenant = 'system'`, "bootstrap-admin-"+userID).
				Scan(&roleID, &roleTenant, &boundUserID)).To(Succeed())
			Expect(roleID).To(Equal(auth.CloudProviderAdminRoleID))
			Expect(roleTenant).To(Equal(auth.SharedTenant))
			Expect(boundUserID).To(Equal(userID))
		}

		assertCounts := func(ctx context.Context, users, bindings int) {
			GinkgoHelper()
			var userCount, bindingCount int
			Expect(observer.QueryRow(ctx, `select
				(select count(*) from users where name = $1 and tenant = 'system'),
				(select count(*) from role_bindings where name like 'bootstrap-admin-%')`, username).
				Scan(&userCount, &bindingCount)).To(Succeed())
			Expect(userCount).To(Equal(users))
			Expect(bindingCount).To(Equal(bindings))
		}

		It("creates the User and RoleBinding on the first admin RPC", func(ctx SpecContext) {
			interceptor, err := auth.NewGrpcJitProvisioningInterceptor().
				SetLogger(logger).
				SetProvisioner(provisioner).
				SetBootstrapAdminIssuer(broker).
				Build()
			Expect(err).ToNot(HaveOccurred())

			requestCtx := auth.ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{
				"preferred_username": username, "iss": broker, "sub": keycloakID,
				"aud": auth.Audience, "groups": []any{"admins"},
			}})
			handlerCalled := false
			handler := func(ctx context.Context, _ any) (any, error) {
				handlerCalled = true
				_, subjectPresent := auth.SubjectFromContextOK(ctx)
				Expect(subjectPresent).To(BeFalse())
				Expect(auth.AuthenticationMethodFromContext(ctx)).To(BeEmpty())
				return nil, nil
			}
			Expect(manager.Run(requestCtx, func(txCtx context.Context) error {
				_, err := interceptor.BootstrapUnaryServer(txCtx, nil, &grpc.UnaryServerInfo{}, handler)
				return err
			})).To(Succeed())
			Expect(handlerCalled).To(BeTrue())
			assertCounts(ctx, 1, 1)
			assertBinding(ctx)
		})

		It("commits one User and binding across concurrent provisioning calls and a repeat", func(ctx SpecContext) {
			run := func() error { return manager.Run(ctx, provision, true) }
			start := make(chan struct{})
			errs := make(chan error, 2)
			for range 2 {
				go func() {
					<-start
					errs <- run()
				}()
			}
			close(start)
			Expect(<-errs).To(Succeed())
			Expect(<-errs).To(Succeed())
			Expect(run()).To(Succeed())
			assertCounts(ctx, 1, 1)
			assertBinding(ctx)
		}, SpecTimeout(time.Minute))

		It("rolls back its writes after a binding failure and can retry", func(ctx SpecContext) {
			_, err := observer.Exec(ctx, `alter table role_bindings add constraint reject_bootstrap
				check (name not like 'bootstrap-admin-%')`)
			Expect(err).ToNot(HaveOccurred())

			// Commit the surrounding transaction so the savepoint has to undo both writes.
			var provisionErr error
			Expect(manager.Run(ctx, func(txCtx context.Context) {
				provisionErr = provision(txCtx, true)
			})).To(Succeed())
			Expect(provisionErr).To(MatchError(ContainSubstring("failed to create bootstrap cloud provider admin RoleBinding")))
			assertCounts(ctx, 0, 0)
			var changes int
			Expect(observer.QueryRow(ctx, `select count(*) from changes where "table" = 'users' and data->>'name' = $1`, username).
				Scan(&changes)).To(Succeed())
			Expect(changes).To(BeZero())

			_, err = observer.Exec(ctx, `alter table role_bindings drop constraint reject_bootstrap`)
			Expect(err).ToNot(HaveOccurred())
			Expect(manager.Run(ctx, provision, true)).To(Succeed())
			assertCounts(ctx, 1, 1)
			assertBinding(ctx)
		})

		It("backfills the binding and restores bootstrap admin authorization", func(ctx SpecContext) {
			Expect(manager.Run(ctx, provision, false)).To(Succeed())
			assertCounts(ctx, 1, 0)

			var decision *auth.AuthzDecision
			Expect(manager.Run(ctx, func(txCtx context.Context) error {
				if err := provision(txCtx, true); err != nil {
					return err
				}
				permissionCatalog, err := catalog.Build(protoregistry.GlobalFiles)
				if err != nil {
					return err
				}
				evaluator, err := auth.NewEvaluator().
					SetUserRoleBindings(broker, database.LoadUserRoleBindings).
					SetRolePermissions(database.LoadRolePermissions, permissionCatalog).
					Build()
				if err != nil {
					return err
				}
				identity := &auth.AuthContext{
					AuthMethod:   "jwt",
					Issuer:       broker,
					Username:     username,
					TokenSubject: keycloakID,
					Organization: []any{auth.SystemTenant},
				}
				subject, err := evaluator.ResolveSubject(txCtx, identity, privatev1.Tenants_List_FullMethodName)
				if err != nil {
					return err
				}
				decision, err = evaluator.Evaluate(auth.ContextWithSubject(txCtx, subject), identity, privatev1.Tenants_List_FullMethodName)
				return err
			})).To(Succeed())
			Expect(decision).ToNot(BeNil())
			Expect(decision.Allowed).To(BeTrue())
			Expect(decision.PlatformScoped).To(BeTrue())
			assertCounts(ctx, 1, 1)
			assertBinding(ctx)

			_, err := observer.Exec(ctx, `delete from role_bindings where name like 'bootstrap-admin-%'`)
			Expect(err).ToNot(HaveOccurred())
			Expect(manager.Run(ctx, provision, true)).To(Succeed())
			assertCounts(ctx, 1, 0)
		})

		It("rejects a bootstrap User with a conflicting Keycloak ID", func(ctx SpecContext) {
			Expect(manager.Run(ctx, provision, false)).To(Succeed())
			_, err := observer.Exec(ctx, `update users
				set data = jsonb_set(data, '{status}', jsonb_build_object('keycloak_user_id', 'different-keycloak-id'), true)
				where name = $1 and tenant = 'system'`, username)
			Expect(err).ToNot(HaveOccurred())
			var storedID string
			Expect(observer.QueryRow(ctx, `select data #>> '{status,keycloak_user_id}'
				from users where name = $1 and tenant = 'system'`, username).Scan(&storedID)).To(Succeed())
			Expect(storedID).To(Equal("different-keycloak-id"))

			var provisionErr error
			Expect(manager.Run(ctx, func(txCtx context.Context) {
				provisionErr = provision(txCtx, true)
			})).To(Succeed())
			Expect(status.Code(provisionErr)).To(Equal(codes.PermissionDenied))
			assertCounts(ctx, 1, 0)
		})
	})
})
