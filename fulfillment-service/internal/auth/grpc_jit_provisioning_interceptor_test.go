/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package auth

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"

	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
)

// mockUserProvisioner is a simple test double for UserProvisioner.
type mockUserProvisioner struct {
	provisionFunc func(ctx context.Context, username, tenant string, claims jwt.MapClaims) error
	callCount     int
	lastUsername  string
	lastTenant    string
	lastClaims    jwt.MapClaims
}

func newMockUserProvisioner() *mockUserProvisioner {
	return &mockUserProvisioner{
		provisionFunc: func(ctx context.Context, username, tenant string, claims jwt.MapClaims) error {
			return nil
		},
	}
}

func (m *mockUserProvisioner) Provision(ctx context.Context, username, tenant string, claims jwt.MapClaims) error {
	m.callCount++
	m.lastUsername = username
	m.lastTenant = tenant
	m.lastClaims = claims
	return m.provisionFunc(ctx, username, tenant, claims)
}

var _ UserProvisioner = (*mockUserProvisioner)(nil)

// mockServerStream is a simple test double for grpc.ServerStream.
type mockServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (m *mockServerStream) Context() context.Context {
	return m.ctx
}

var _ = Describe("JIT Provisioning Interceptor", func() {
	var (
		ctx             context.Context
		interceptor     *GrpcJitProvisioningInterceptor
		mockProvisioner *mockUserProvisioner
		handler         grpc.UnaryHandler
		handlerCalled   bool
	)

	// createKeycloakUserToken creates a token resembling the ones issued by Keycloak for regular users.
	createKeycloakUserToken := func(tenant, name string, overrides jwt.MapClaims) *jwt.Token {
		now := time.Now()
		claims := jwt.MapClaims{
			"auth_time": now.Unix(),
			"azp":       "osac-cli",
			"exp":       now.Add(time.Hour).Unix(),
			"organization": []any{
				tenant,
			},
			"iat":      now.Unix(),
			"iss":      "https://keycloak.keycloak.svc.cluster.local:8000/realms/osac",
			"jti":      uuid.New(),
			"scope":    "openid organization",
			"sid":      uuid.New(),
			"sub":      uuid.New(),
			"typ":      "Bearer",
			"username": name,
		}
		maps.Copy(claims, overrides)
		return testing.MakeTokenObject(nil, claims)
	}

	BeforeEach(func() {
		var err error

		// Create a context:
		ctx = context.Background()

		// Reset handler tracking:
		handlerCalled = false

		// Create a mock user provisioner:
		mockProvisioner = newMockUserProvisioner()

		// Create a mock handler:
		handler = func(ctx context.Context, req any) (any, error) {
			handlerCalled = true
			return nil, nil
		}

		// Create the interceptor with JIT provisioning enabled:
		interceptor, err = NewGrpcJitProvisioningInterceptor().
			SetLogger(logger).
			SetProvisioner(mockProvisioner).
			Build()
		Expect(err).ToNot(HaveOccurred())
	})

	Describe("Builder validation", func() {
		It("Requires a logger", func() {
			_, err := NewGrpcJitProvisioningInterceptor().
				SetProvisioner(mockProvisioner).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("logger is mandatory"))
		})

		It("Allows nil provisioner", func() {
			interceptor, err := NewGrpcJitProvisioningInterceptor().
				SetLogger(logger).
				SetProvisioner(nil).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(interceptor).ToNot(BeNil())
		})
	})

	Describe("User provisioning", func() {
		It("Provisions a new user in the home tenant even when other tenants are visible", func() {
			token := createKeycloakUserToken("tenant1", "alice", jwt.MapClaims{
				"email":          "alice@example.com",
				"email_verified": true,
				"name":           "Alice Smith",
			})
			ctx = ContextWithToken(ctx, token)

			subject := &Subject{
				User:    "alice",
				Tenant:  "tenant1",
				Tenants: collections.NewSet("tenant1", SharedTenant),
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())

			// Verify provisioner was called:
			Expect(mockProvisioner.callCount).To(Equal(1))
			Expect(mockProvisioner.lastUsername).To(Equal("alice"))
			Expect(mockProvisioner.lastTenant).To(Equal("tenant1"))
			Expect(mockProvisioner.lastClaims["email"]).To(Equal("alice@example.com"))
			Expect(mockProvisioner.lastClaims["name"]).To(Equal("Alice Smith"))
		})

		It("Does not provision managed service accounts as users", func() {
			token := createKeycloakUserToken("tenant1", "service-account-client", nil)
			ctx = ContextWithToken(ctx, token)
			ctx = ContextWithSubject(ctx, &Subject{
				User:                  "service-account-client",
				Tenant:                "tenant1",
				Tenants:               collections.NewSet("tenant1"),
				ManagedServiceAccount: true,
			})

			_, err := interceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{}, handler)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Does not provision a recognized non-managed JWT service account as a user", func() {
			ctx = ContextWithToken(ctx, createKeycloakUserToken("tenant1", "service-account-automation", nil))
			ctx = ContextWithSubject(ctx, &Subject{
				User:               "service-account-automation",
				Tenant:             "tenant1",
				ServiceAccountName: "service-account-automation",
			})

			_, err := interceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{}, handler)
			Expect(err).NotTo(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(BeZero())
		})

		It("Uses a short transaction when only a transaction manager is present", func() {
			ctrl := gomock.NewController(GinkgoT())
			manager := database.NewMockTxManager(ctrl)
			tx := database.NewMockTx(ctrl)
			manager.EXPECT().Begin(gomock.Any()).Return(tx, nil)
			tx.EXPECT().ReportError(gomock.Any())
			tx.EXPECT().End(gomock.Any()).Return(nil)

			token := createKeycloakUserToken("tenant1", "alice", nil)
			ctx = ContextWithToken(ctx, token)
			ctx = ContextWithSubject(ctx, &Subject{User: "alice", Tenant: "tenant1"})
			ctx = database.TxManagerIntoContext(ctx, manager)
			mockProvisioner.provisionFunc = func(ctx context.Context, _, _ string, _ jwt.MapClaims) error {
				_, err := database.TxFromContext(ctx)
				Expect(err).ToNot(HaveOccurred())
				return nil
			}
			handler = func(ctx context.Context, req any) (any, error) {
				_, err := database.TxFromContext(ctx)
				Expect(err).To(MatchError("failed to get transaction from context"))
				handlerCalled = true
				return nil, nil
			}

			_, err := interceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{}, handler)
			Expect(err).ToNot(HaveOccurred())
			Expect(mockProvisioner.callCount).To(Equal(1))
			Expect(handlerCalled).To(BeTrue())
		})

		It("Does not provision when no provisioner is configured", func() {
			var err error
			interceptor, err = NewGrpcJitProvisioningInterceptor().
				SetLogger(logger).
				Build()
			Expect(err).ToNot(HaveOccurred())

			token := createKeycloakUserToken("tenant1", "bob", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "bob",
				Tenant: "tenant1",
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err = interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
		})

		It("Does not infer a home tenant from a single visible tenant", func() {
			token := createKeycloakUserToken("tenant1", "david", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:    "david",
				Tenants: collections.NewSet("tenant1"),
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Does not provision when multiple organizations leave the home tenant unknown", func() {
			token := createKeycloakUserToken("tenant1", "eve", jwt.MapClaims{
				"organization": []any{"tenant1", "tenant2", "tenant3"},
			})
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:    "eve",
				Tenants: collections.NewSet("tenant1", "tenant2", "tenant3"),
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Provisions platform admins with universal visibility", func() {
			token := createKeycloakUserToken("tenant1", "frank", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:    "frank",
				Tenant:  SystemTenant,
				Tenants: AllTenants,
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			// Verify provisioner was called:
			Expect(mockProvisioner.callCount).To(Equal(1))
			Expect(mockProvisioner.lastUsername).To(Equal("frank"))
			Expect(mockProvisioner.lastTenant).To(Equal(SystemTenant))
		})

		It("Provisions users with system tenant", func() {
			token := createKeycloakUserToken(SystemTenant, "admin", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "admin",
				Tenant: SystemTenant,
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			// Verify provisioner was called:
			Expect(mockProvisioner.callCount).To(Equal(1))
			Expect(mockProvisioner.lastUsername).To(Equal("admin"))
			Expect(mockProvisioner.lastTenant).To(Equal(SystemTenant))
		})

		It("Does not provision users with shared tenant", func() {
			token := createKeycloakUserToken(SharedTenant, "shared-user", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "shared-user",
				Tenant: SharedTenant,
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Does not provision when token is not in context", func() {
			// No token in context
			subject := &Subject{
				User:   "george",
				Tenant: "tenant1",
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Does not provision when token has non-MapClaims", func() {
			// Create a token with non-MapClaims type
			token := &jwt.Token{
				Claims: jwt.RegisteredClaims{
					Subject: "harry",
				},
			}
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "harry",
				Tenant: "tenant1",
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		It("Fails request when provisioner fails", func() {
			token := createKeycloakUserToken("tenant1", "iris", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "iris",
				Tenant: "tenant1",
			}
			ctx = ContextWithSubject(ctx, subject)

			// Configure provisioner to return error:
			mockProvisioner.provisionFunc = func(ctx context.Context, username, tenant string, claims jwt.MapClaims) error {
				return errors.New("database connection failed")
			}

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			// Provisioning failure should block the request
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("user provisioning failed"))
			Expect(err.Error()).To(ContainSubstring("database connection failed"))
			Expect(handlerCalled).To(BeFalse())
			// Verify provisioner was called
			Expect(mockProvisioner.callCount).To(Equal(1))
		})

		It("Passes correct claims to provisioner", func() {
			token := createKeycloakUserToken("tenant1", "judy", jwt.MapClaims{
				"email":          "judy@example.com",
				"email_verified": true,
				"name":           "Judy Lee",
				"custom_field":   "custom_value",
			})
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:   "judy",
				Tenant: "tenant1",
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())

			// Verify all claims were passed:
			Expect(mockProvisioner.callCount).To(Equal(1))
			Expect(mockProvisioner.lastUsername).To(Equal("judy"))
			Expect(mockProvisioner.lastTenant).To(Equal("tenant1"))
			Expect(mockProvisioner.lastClaims["email"]).To(Equal("judy@example.com"))
			Expect(mockProvisioner.lastClaims["email_verified"]).To(BeTrue())
			Expect(mockProvisioner.lastClaims["name"]).To(Equal("Judy Lee"))
			Expect(mockProvisioner.lastClaims["custom_field"]).To(Equal("custom_value"))
			Expect(mockProvisioner.lastClaims["username"]).To(Equal("judy"))
		})

		It("Invokes handler even when provisioning is skipped", func() {
			token := createKeycloakUserToken("tenant1", "karl", nil)
			ctx = ContextWithToken(ctx, token)
			subject := &Subject{
				User:    "karl",
				Tenants: collections.NewSet("tenant1", "tenant2"), // Multiple tenants
			}
			ctx = ContextWithSubject(ctx, subject)

			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/List",
				},
				handler,
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handlerCalled).To(BeTrue())
			Expect(mockProvisioner.callCount).To(Equal(0))
		})

		Describe("Stream provisioning", func() {
			var (
				streamHandler       grpc.StreamHandler
				streamHandlerCalled bool
			)

			BeforeEach(func() {
				streamHandlerCalled = false
				streamHandler = func(srv any, stream grpc.ServerStream) error {
					streamHandlerCalled = true
					return nil
				}
			})

			It("Skips provisioning and calls handler for authenticated stream", func() {
				token := createKeycloakUserToken("tenant1", "alice-stream", jwt.MapClaims{
					"email":          "alice-stream@example.com",
					"email_verified": true,
					"name":           "Alice Stream",
				})
				ctx = ContextWithToken(ctx, token)

				subject := &Subject{
					User:   "alice-stream",
					Tenant: "tenant1",
				}
				ctx = ContextWithSubject(ctx, subject)

				stream := &mockServerStream{ctx: ctx}
				err := interceptor.StreamServer(
					nil,
					stream,
					&grpc.StreamServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Watch",
					},
					streamHandler,
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(streamHandlerCalled).To(BeTrue())

				// Provisioner must not be called for streaming RPCs: TxInterceptor
				// does not cover streaming calls, so there is never a DB transaction
				// in context. Provisioning happens on the user's first unary call.
				Expect(mockProvisioner.callCount).To(Equal(0))
			})

			It("Does not provision when subject has multiple tenants", func() {
				token := createKeycloakUserToken("tenant1", "charlie-stream", nil)
				ctx = ContextWithToken(ctx, token)
				subject := &Subject{
					User:    "charlie-stream",
					Tenants: collections.NewSet("tenant1", "tenant2"),
				}
				ctx = ContextWithSubject(ctx, subject)

				stream := &mockServerStream{ctx: ctx}
				err := interceptor.StreamServer(
					nil,
					stream,
					&grpc.StreamServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Watch",
					},
					streamHandler,
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(streamHandlerCalled).To(BeTrue())
				Expect(mockProvisioner.callCount).To(Equal(0))
			})
		})
	})
})
