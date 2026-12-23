/*
Copyright (c) 2025 Red Hat, Inc.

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
	"fmt"
	"maps"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	k8sfiles "github.com/osac-project/osac/fulfillment-service/internal/kubernetes/files"
	"github.com/osac-project/osac/fulfillment-service/internal/testing"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("Role authorization interceptor", func() {
	DescribeTable("uses authn's guest marker rather than an anonymous-method allowlist",
		func(ctx context.Context, subject *Subject, token *jwt.Token, code grpccodes.Code) {
			evaluator := NewMockAuthorizationEvaluator(gomock.NewController(GinkgoT()))
			if subject != nil && subject != Guest && token != nil {
				evaluator.EXPECT().Evaluate(gomock.Any(), gomock.Any(), gomock.Any()).
					Return(&AuthzDecision{Allowed: false}, nil)
			}
			interceptor, err := NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
			Expect(err).NotTo(HaveOccurred())
			if subject != nil {
				ctx = ContextWithSubject(ctx, subject)
			}
			if token != nil {
				ctx = ContextWithToken(ctx, token)
			}
			handled := false
			_, err = interceptor.UnaryServer(ctx, nil,
				&grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Capabilities/Get"},
				func(result context.Context, _ any) (any, error) {
					Expect(SubjectFromContext(result)).To(BeIdenticalTo(Guest))
					handled = true
					return nil, nil
				})
			Expect(grpcstatus.Code(err)).To(Equal(code))
			Expect(handled).To(Equal(code == grpccodes.OK))
		},
		Entry("Guest supplied by authn", Guest, nil, grpccodes.OK),
		Entry("missing subject on a public anonymous endpoint", nil, nil, grpccodes.Unauthenticated),
		Entry("token without an authn subject", nil, &jwt.Token{Claims: jwt.MapClaims{"preferred_username": "caller"}}, grpccodes.Unauthenticated),
		Entry("ordinary subject without a token", &Subject{User: "caller"}, nil, grpccodes.Unauthenticated),
		Entry("guest-shaped subject is not the trusted marker", &Subject{User: "guest"}, nil, grpccodes.Unauthenticated),
		Entry("authenticated user named guest still requires authorization", &Subject{User: "guest"},
			&jwt.Token{Claims: jwt.MapClaims{"preferred_username": "guest"}}, grpccodes.PermissionDenied),
	)

	Describe("Creation", func() {
		It("Can be built if all the required parameters are set", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin"}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			interceptor, err := NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				Build()
			Expect(err).ToNot(HaveOccurred())
			Expect(interceptor).ToNot(BeNil())
		})

		It("Can't be built without a logger", func() {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin"}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			interceptor, err := NewGrpcAuthzInterceptor().
				SetEvaluator(evaluator).
				Build()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("logger is mandatory"))
			Expect(interceptor).To(BeNil())
		})
	})

	Describe("Permission checks", func() {
		var interceptor *GrpcAuthzInterceptor

		// Determine the namespace the interceptor will use, following the same logic as Build():
		// read from the Kubernetes namespace file, falling back to the default.
		testNamespace := grpcAuthzDefaultNamespace
		if nsBytes, err := os.ReadFile(k8sfiles.ServiceAccountNamespace); err == nil {
			if ns := strings.TrimSpace(string(nsBytes)); ns != "" {
				testNamespace = ns
			}
		}

		// createKubernetesToken creates a token resembling the ones issued by the Kubernetes service account
		// token issuer.
		createKubernetesToken := func(namespace, name string, overrides jwt.MapClaims) *jwt.Token {
			now := time.Now()
			claims := jwt.MapClaims{
				"aud": []any{
					"https://kubernetes.default.svc.cluster.local",
				},
				"exp": now.Add(time.Hour).Unix(),
				"iat": now.Unix(),
				"iss": "https://kubernetes.default.svc.cluster.local",
				"jti": uuid.New(),
				"nbf": now.Unix(),
				"sub": fmt.Sprintf("system:serviceaccount:%s:%s", namespace, name),
				"kubernetes.io": map[string]any{
					"namespace": namespace,
					"serviceaccount": map[string]any{
						"name": name,
						"uid":  uuid.New(),
					},
				},
			}
			maps.Copy(claims, overrides)
			return testing.MakeTokenObject(nil, claims)
		}

		// createKeycloakServiceAccountToken creates a token resembling the ones issued by the Keycloak for
		// service accounts.
		createKeycloakServiceAccountToken := func(name string, overrides jwt.MapClaims) *jwt.Token {
			now := time.Now()
			claims := jwt.MapClaims{
				"acr":            "1",
				"azp":            name,
				"email_verified": true,
				"exp":            now.Add(time.Hour).Unix(),
				"iat":            now.Unix(),
				"iss":            testRoleIssuer,
				"jti":            uuid.New(),
				"scope":          "openid email profile",
				"sub":            uuid.New(),
				"typ":            "Bearer",
				"username":       fmt.Sprintf("service-account-%s", name),
			}
			maps.Copy(claims, overrides)
			return testing.MakeTokenObject(nil, claims)
		}

		// createKeycloakUserToken creates a token resembling the ones issued by the Keycloak for regular users.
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
				"iss":      testRoleIssuer,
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
		withSubject := func(ctx context.Context, token *jwt.Token) context.Context {
			identity, err := ExtractAuthContext(token)
			Expect(err).ToNot(HaveOccurred())
			subject, err := interceptor.evaluator.(SubjectResolver).ResolveSubject(ctx, identity, "")
			Expect(err).ToNot(HaveOccurred())
			return ContextWithSubject(ctx, subject)
		}

		BeforeEach(func() {
			var err error

			// Create the authorization evaluator with emergency service accounts:
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{
					"admin",
					"template-publisher",
					"osac-operator",
					"osac-operator-controller-manager",
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			// Create the interceptor:
			interceptor, err = NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				Build()
			Expect(err).ToNot(HaveOccurred())
		})

		It("Allows guest on the anonymous part of the public API", func(ctx context.Context) {
			ctx = ContextWithSubject(ctx, Guest)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Capabilities/Get",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject).To(Equal(Guest))
					Expect(subject.Tenant).To(BeEmpty())
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Denies guest on the reflection API", func(ctx context.Context) {
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.Unauthenticated))
			Expect(status.Message()).To(Equal(
				"method '/grpc.reflection.v1.ServerReflection/ServerReflectionInfo' requires authentication",
			))
			Expect(handled).To(BeFalse())
		})

		It("Allows authenticated client on the reflection API", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
				"realm_access": map[string]any{"roles": []any{}},
			})
			ctx = ContextWithToken(ctx, token)
			ctx = withSubject(ctx, token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal("my-user"))
					Expect(subject.Tenant).To(Equal("my-tenant"))
					Expect(subject.Tenants.Finite()).To(BeTrue())
					Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		DescribeTable("Allows platform administrators without a tenant delegation decision",
			func(ctx context.Context, method string, organizations []any, homeTenant string) {
				token := createKeycloakUserToken(SystemTenant, "my-user", jwt.MapClaims{
					"iss": testRoleIssuer, "sub": CloudProviderAdminRole, "organization": organizations,
				})
				ctx = ContextWithToken(ctx, token)
				ctx = withSubject(ctx, token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal("my-user"))
						Expect(subject.Tenant).To(Equal(SystemTenant))
						Expect(subject.PlatformScoped).To(BeTrue())
						Expect(subject.HomeTenant).To(Equal(homeTenant))
						Expect(subject.Tenants.Universal()).To(BeTrue())
						_, scoped := RoleMutationDecisionFromContext(ctx)
						Expect(scoped).To(BeFalse())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			}, Entry("reflection", "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
				[]any{SystemTenant}, SystemTenant),
			Entry("public Role Create", publicv1.Roles_Create_FullMethodName, []any{SystemTenant}, SystemTenant),
			Entry("public Role Create with a tenant home", publicv1.Roles_Create_FullMethodName,
				[]any{"tenant-a"}, "tenant-a"),
			Entry("public Role Create with an unknown home tenant", publicv1.Roles_Create_FullMethodName,
				[]any{"tenant-a", "tenant-b"}, ""),
		)

		It("Allows guest on the health check API", func(ctx context.Context) {
			ctx = ContextWithSubject(ctx, Guest)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/grpc.health.v1.Health/Check",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject).To(Equal(Guest))
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Denies guest on the private API", func(ctx context.Context) {
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.private.v1.Hubs/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.Unauthenticated))
			Expect(status.Message()).To(Equal(
				"method '/osac.private.v1.Hubs/Create' requires authentication",
			))
			Expect(handled).To(BeFalse())
		})

		DescribeTable(
			"Allows selected Kubernetes service accounts on the private API",
			func(ctx context.Context, namespace, name string) {
				token := createKubernetesToken(namespace, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Hubs/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(name))
						Expect(subject.PlatformScoped).To(BeTrue())
						Expect(subject.HomeTenant).To(Equal(namespace))
						Expect(subject.Tenants.Universal()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Administrator",
				testNamespace, "admin",
			),
			Entry(
				"Template publisher",
				testNamespace, "template-publisher",
			),
			Entry(
				"Controller manager",
				testNamespace, "osac-operator",
			),
			Entry(
				"Alternative controller manager",
				testNamespace, "osac-operator-controller-manager",
			),
		)

		DescribeTable(
			"Allows selected Kubernetes service accounts on the public API",
			func(ctx context.Context, namespace, name string) {
				token := createKubernetesToken(namespace, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(name))
						Expect(subject.Tenants.Universal()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Administrator",
				testNamespace, "admin",
			),
			Entry(
				"Template publisher",
				testNamespace, "template-publisher",
			),
			Entry(
				"Controller manager",
				testNamespace, "osac-operator-controller-manager",
			),
		)

		DescribeTable(
			"Denies other Kubernetes service accounts on the private API",
			func(ctx context.Context, namespace, name string) {
				token := createKubernetesToken(namespace, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Hubs/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry(
				"Administrator, but wrong namespace",
				"junk", "admin",
			),
			Entry(
				"Template publisher, but wrong name",
				"junk", "template-publisher",
			),
			Entry(
				"Controller manager, but wrong namespace",
				"junk", "osac-operator-controller-manager",
			),
			Entry(
				"Right namespace, but wrong name",
				testNamespace, "junk",
			),
		)

		DescribeTable(
			"Allows other Kubernetes service accounts on the public API",
			func(ctx context.Context, namespace, name string) {
				token := createKubernetesToken(namespace, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(name))
						Expect(subject.Tenant).To(Equal(namespace))
						Expect(subject.Tenants.Finite()).To(BeTrue())
						Expect(subject.Tenants.Inclusions()).To(ConsistOf(namespace))
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Service account in a different namesspace",
				"my-tenant", "my-sa",
			),
		)

		DescribeTable(
			"Allows selected Keycloak service accounts on the private API",
			func(ctx context.Context, name string) {
				token := createKeycloakServiceAccountToken(name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Hubs/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(fmt.Sprintf("service-account-%s", name)))
						Expect(subject.Tenants.Universal()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Administrator",
				"osac-admin",
			),
			Entry(
				"Controller",
				"osac-controller",
			),
		)

		DescribeTable(
			"Allows selected Keycloak service accounts on the public API",
			func(ctx context.Context, name string) {
				token := createKeycloakServiceAccountToken(name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(fmt.Sprintf("service-account-%s", name)))
						Expect(subject.Tenants.Universal()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Administrator",
				"osac-admin",
			),
			Entry(
				"Controller",
				"osac-controller",
			),
		)

		DescribeTable(
			"Allows other Keycloak service accounts on the public API",
			func(ctx context.Context, name string) {
				token := createKeycloakServiceAccountToken(name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(fmt.Sprintf("service-account-%s", name)))
						Expect(subject.Tenants.Empty()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Random service account",
				"my-sa",
			),
		)

		DescribeTable(
			"Denies other Keycloak service accounts on the private API",
			func(ctx context.Context, name string) {
				token := createKeycloakServiceAccountToken(name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Hubs/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry(
				"Random service account",
				"my-sa",
			),
		)

		// The CSI driver's Keycloak service account is granted the dedicated
		// 'osac-csi-driver' realm role. Authorization keys on that role -
		// assigned only by a realm administrator - not on the username, so an
		// ordinary user cannot obtain CSI permissions by choosing a matching
		// username (OSAC-3279). TEMPORARY (OSAC-4109): the driver uses a single
		// shared client, so the identity is granted universal tenant scope; the
		// tenant is carried on the request. Reverts to per-tenant scope when
		// per-tenant 'osac-csi-driver-<tenant>' clients land (OSAC-4197).
		createCSIToken := func() *jwt.Token {
			return createKeycloakServiceAccountToken("osac-csi-driver", jwt.MapClaims{
				"realm_access": map[string]any{
					"roles": []any{"osac-csi-driver"},
				},
			})
		}

		DescribeTable(
			"Allows the CSI service account on the permitted private Volume methods",
			func(ctx context.Context, method string) {
				csiToken := createCSIToken()
				ctx = withSubject(ContextWithToken(ctx, csiToken), csiToken)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal("service-account-osac-csi-driver"))
						Expect(subject.Tenant).To(Equal(SystemTenant))
						// TEMPORARY (OSAC-4109): the shared CSI client is granted
						// universal tenant scope; the tenant is carried on the
						// request rather than enforced by identity. Reverts to
						// tenant-scoped with per-tenant clients (OSAC-4197).
						Expect(subject.Tenants.Universal()).To(BeTrue())
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry("Create", "/osac.private.v1.Volumes/Create"),
			Entry("Get", "/osac.private.v1.Volumes/Get"),
			Entry("Delete", "/osac.private.v1.Volumes/Delete"),
			Entry("List", "/osac.private.v1.Volumes/List"),
		)

		DescribeTable(
			"Denies the CSI service account outside the permitted Volume methods",
			func(ctx context.Context, method string) {
				csiToken := createCSIToken()
				ctx = withSubject(ContextWithToken(ctx, csiToken), csiToken)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			// Volume methods NOT granted to the CSI identity:
			Entry("Volumes Update", "/osac.private.v1.Volumes/Update"),
			Entry("Volumes Signal", "/osac.private.v1.Volumes/Signal"),
			// Other private services must be denied:
			Entry("Hubs Create", "/osac.private.v1.Hubs/Create"),
			Entry("StorageBackends Create", "/osac.private.v1.StorageBackends/Create"),
			// The CSI identity is not a general client: the public API is denied
			// even for methods a normal client could call.
			Entry("Public Clusters Create", "/osac.public.v1.Clusters/Create"),
			Entry("Public Clusters Get", "/osac.public.v1.Clusters/Get"),
		)

		// Authorization must key on the 'osac-csi-driver' realm role, not the
		// username. An identity that merely looks like a CSI service account -
		// whether a regular user with a CSI-shaped username or a service account
		// without the role - must be denied.
		DescribeTable(
			"Denies identities that lack the osac-csi-driver realm role on the Volume API",
			func(ctx context.Context, token *jwt.Token) {
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Volumes/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry(
				"Regular user with a CSI-shaped username but no role",
				createKeycloakUserToken("acme", "service-account-osac-csi-acme", nil),
			),
			Entry(
				"Service account with a CSI-shaped name but no role",
				createKeycloakServiceAccountToken("osac-csi-acme", jwt.MapClaims{
					"organization": []any{"acme"},
				}),
			),
		)

		DescribeTable(
			"Classifies Keycloak service accounts on permitted writes",
			func(ctx context.Context, token *jwt.Token, accountName string) {
				ctx = ContextWithToken(ctx, token)
				ctx = withSubject(ctx, token)
				result, err := interceptor.UnaryServer(ctx, nil,
					&grpc.UnaryServerInfo{FullMethod: publicv1.Clusters_Create_FullMethodName},
					func(ctx context.Context, _ any) (any, error) {
						return SubjectFromContext(ctx), nil
					},
				)
				Expect(err).NotTo(HaveOccurred())
				Expect(result).To(BeAssignableToTypeOf(&Subject{}))
				subject := result.(*Subject)
				Expect(subject.ServiceAccountName).To(Equal(accountName))
				Expect(subject.ManagedServiceAccount).To(BeFalse())
				Expect(subject.Tenant).To(Equal("acme"))
			},
			Entry("An unlisted client", createKeycloakServiceAccountToken("automation", jwt.MapClaims{
				"organization": []any{"acme"},
				"client_id":    "automation",
			}), "service-account-automation"),
			Entry("A legacy token without the client ID mapper",
				createKeycloakServiceAccountToken("automation", jwt.MapClaims{"organization": []any{"acme"}}),
				"service-account-automation"),
			Entry("A login with only a service-account-shaped username",
				createKeycloakUserToken("acme", "service-account-automation", nil), ""),
			Entry("A conflicting client ID", createKeycloakServiceAccountToken("automation", jwt.MapClaims{
				"organization": []any{"acme"},
				"client_id":    "other-client",
			}), ""),
		)

		DescribeTable(
			"Allows Keycloak users on the public API",
			func(ctx context.Context, tenant, name string) {
				token := createKeycloakUserToken(tenant, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.public.v1.Clusters/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal(name))
						Expect(subject.Tenants.Finite()).To(BeTrue())
						Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry(
				"Random user",
				"my-tenant", "my-user",
			),
		)

		DescribeTable(
			"Allows Keycloak users on public networking APIs",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{FullMethod: method},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry("VirtualNetworks Create", "/osac.public.v1.VirtualNetworks/Create"),
			Entry("VirtualNetworks Get", "/osac.public.v1.VirtualNetworks/Get"),
			Entry("VirtualNetworks List", "/osac.public.v1.VirtualNetworks/List"),
			Entry("VirtualNetworks Delete", "/osac.public.v1.VirtualNetworks/Delete"),
			Entry("Subnets Create", "/osac.public.v1.Subnets/Create"),
			Entry("Subnets Get", "/osac.public.v1.Subnets/Get"),
			Entry("Subnets List", "/osac.public.v1.Subnets/List"),
			Entry("Subnets Delete", "/osac.public.v1.Subnets/Delete"),
			Entry("SecurityGroups Create", "/osac.public.v1.SecurityGroups/Create"),
			Entry("SecurityGroups Get", "/osac.public.v1.SecurityGroups/Get"),
			Entry("SecurityGroups List", "/osac.public.v1.SecurityGroups/List"),
			Entry("SecurityGroups Delete", "/osac.public.v1.SecurityGroups/Delete"),
			Entry("SecurityGroups Update", "/osac.public.v1.SecurityGroups/Update"),
			Entry("ExternalIPs Create", "/osac.public.v1.ExternalIPs/Create"),
			Entry("ExternalIPs Get", "/osac.public.v1.ExternalIPs/Get"),
			Entry("ExternalIPs List", "/osac.public.v1.ExternalIPs/List"),
			Entry("ExternalIPs Delete", "/osac.public.v1.ExternalIPs/Delete"),
			Entry("ExternalIPAttachments Create", "/osac.public.v1.ExternalIPAttachments/Create"),
			Entry("ExternalIPAttachments Get", "/osac.public.v1.ExternalIPAttachments/Get"),
			Entry("ExternalIPAttachments List", "/osac.public.v1.ExternalIPAttachments/List"),
			Entry("ExternalIPAttachments Delete", "/osac.public.v1.ExternalIPAttachments/Delete"),
			Entry("NATGateways Create", "/osac.public.v1.NATGateways/Create"),
			Entry("NATGateways Get", "/osac.public.v1.NATGateways/Get"),
			Entry("NATGateways List", "/osac.public.v1.NATGateways/List"),
			Entry("NATGateways Delete", "/osac.public.v1.NATGateways/Delete"),
		)

		DescribeTable(
			"Restricts FabricDomain writes to platform admins and preserves tenant reads",
			func(ctx context.Context, token *jwt.Token, admin bool) {
				ctx = withSubject(ContextWithToken(ctx, token), token)
				for _, api := range []string{"public", "private"} {
					for _, operation := range []string{"Create", "Get", "List", "Update", "Delete"} {
						if api == "public" && operation == "Update" {
							continue // Public FabricDomains has no Update RPC.
						}
						method := fmt.Sprintf("/osac.%s.v1.FabricDomains/%s", api, operation)
						handled := false
						_, err := interceptor.UnaryServer(ctx, nil,
							&grpc.UnaryServerInfo{FullMethod: method},
							func(ctx context.Context, req any) (any, error) {
								handled = true
								if !admin {
									Expect(SubjectFromContext(ctx).Tenants.Inclusions()).To(ConsistOf("my-tenant"))
								}
								return nil, nil
							})
						allowed := admin || api == "public" && (operation == "Get" || operation == "List")
						if allowed {
							Expect(err).ToNot(HaveOccurred(), method)
						} else {
							Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied), method)
						}
						Expect(handled).To(Equal(allowed), method)
					}
				}
			},
			Entry("Tenant user", createKeycloakUserToken("my-tenant", "my-user", nil), false),
			Entry("Tenant admin", createKeycloakUserToken("my-tenant", "tenant-admin", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": "tenant-admin",
			}), false),
			Entry("Tenant IdP manager", createKeycloakUserToken("my-tenant", "idp-manager", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": "tenant-idp-manager",
			}), false),
			Entry("Platform binding", createKeycloakUserToken(SystemTenant, "platform-admin", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": CloudProviderAdminRole,
			}), true),
			Entry("Legacy admin group", createKeycloakUserToken("my-tenant", "legacy-admin", jwt.MapClaims{
				"groups": []any{"admins"},
			}), false),
			Entry("Admin service account", createKeycloakServiceAccountToken("osac-admin", nil), true),
			Entry("Controller service account", createKeycloakServiceAccountToken("osac-controller", nil), true),
			Entry("Emergency service account", createKubernetesToken(testNamespace, "admin", nil), true),
		)

		DescribeTable(
			"Denies Keycloak users on public networking Update APIs",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{FullMethod: method},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry("VirtualNetworks Update", "/osac.public.v1.VirtualNetworks/Update"),
			Entry("Subnets Update", "/osac.public.v1.Subnets/Update"),
			Entry("ExternalIPs Update", "/osac.public.v1.ExternalIPs/Update"),
			Entry("ExternalIPAttachments Update", "/osac.public.v1.ExternalIPAttachments/Update"),
			Entry("NATGateways Update", "/osac.public.v1.NATGateways/Update"),
		)

		It("Allows regular users to browse add-on operators", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", nil)
			ctx = withSubject(ContextWithToken(ctx, token), token)
			for _, method := range []string{
				"/osac.public.v1.AddOnOperators/List",
				"/osac.public.v1.AddOnOperators/Get",
			} {
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{FullMethod: method},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			}
		})

		DescribeTable(
			"Denies Keycloak users on the private API",
			func(ctx context.Context, tenant, name string) {
				token := createKeycloakUserToken(tenant, name, nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: "/osac.private.v1.Hubs/Create",
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry(
				"Random user",
				"my-tenant", "my-user",
			),
		)

		DescribeTable(
			"Allows Keycloak users on the public Secrets API",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal("my-user"))
						Expect(subject.Tenants.Finite()).To(BeTrue())
						Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry("List", "/osac.public.v1.Secrets/List"),
			Entry("Get", "/osac.public.v1.Secrets/Get"),
			Entry("Create", "/osac.public.v1.Secrets/Create"),
			Entry("Update", "/osac.public.v1.Secrets/Update"),
			Entry("Delete", "/osac.public.v1.Secrets/Delete"),
		)

		DescribeTable(
			"Allows Keycloak users on the public Volumes API",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal("my-user"))
						Expect(subject.Tenants.Finite()).To(BeTrue())
						Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry("List", "/osac.public.v1.Volumes/List"),
			Entry("Get", "/osac.public.v1.Volumes/Get"),
			Entry("Create", "/osac.public.v1.Volumes/Create"),
			Entry("Update", "/osac.public.v1.Volumes/Update"),
			Entry("Delete", "/osac.public.v1.Volumes/Delete"),
		)

		DescribeTable(
			"Denies Keycloak users on the private Secrets API",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", nil)
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry("List", "/osac.private.v1.Secrets/List"),
			Entry("Get", "/osac.private.v1.Secrets/Get"),
			Entry("Create", "/osac.private.v1.Secrets/Create"),
			Entry("Update", "/osac.private.v1.Secrets/Update"),
			Entry("Delete", "/osac.private.v1.Secrets/Delete"),
			Entry("Signal", "/osac.private.v1.Secrets/Signal"),
		)

		It("Allows tenant admin to manage users", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": "tenant-admin",
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Users/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal("my-user"))
					Expect(subject.Tenant).To(Equal("my-tenant"))
					Expect(subject.Tenants.Finite()).To(BeTrue())
					Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Denies regular user from managing users", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
				"realm_access": map[string]any{
					"roles": []any{},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Users/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(status.Message()).To(Equal("permission denied"))
			Expect(handled).To(BeFalse())
		})

		It("Denies elevated API privileges from the admins group", func(ctx context.Context) {
			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": nil,
				"groups": []any{
					"admins",
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Users/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal("my-user"))
					Expect(subject.Tenants.Universal()).To(BeTrue())
					handled = true
					return nil, nil
				},
			)
			Expect(grpcstatus.Code(err)).To(Equal(grpccodes.PermissionDenied))
			Expect(handled).To(BeFalse())
		})

		It("Allows tenant admin to manage project memberships", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": "tenant-admin",
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal("my-user"))
					Expect(subject.Tenants.Finite()).To(BeTrue())
					Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Denies regular user from creating project memberships", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
				"realm_access": map[string]any{
					"roles": []any{},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).To(HaveOccurred())
			status, ok := grpcstatus.FromError(err)
			Expect(ok).To(BeTrue())
			Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
			Expect(handled).To(BeFalse())
		})

		It("Allows regular user to list project memberships", func(ctx context.Context) {
			token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/List",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Allows project manager to create project memberships", func(ctx context.Context) {
			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": map[string]any{
					"my-tenant": map[string]any{
						"groups": []any{
							"/my-project/system:managers",
						},
					},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				publicv1.ProjectMembershipsCreateRequest_builder{
					Object: publicv1.ProjectMembership_builder{
						Metadata: publicv1.Metadata_builder{
							Project: "my-project",
						}.Build(),
					}.Build(),
				}.Build(),
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("does not let a reserved project group distinguish an ID from a missing one", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())
			fetch := func(_ context.Context, id string) *ObjectMetadata {
				if id == "hidden" {
					return &ObjectMetadata{Tenant: "my-tenant", Name: "system"}
				}
				return nil
			}
			interceptor, err := NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).
				SetMetadataFetcher(fetch).Build()
			Expect(err).NotTo(HaveOccurred())
			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": map[string]any{"my-tenant": map[string]any{
					"groups": []any{"/system/system:managers"},
				}},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handler := func(context.Context, any) (any, error) {
				return nil, grpcstatus.Error(grpccodes.NotFound, "project not found")
			}
			info := &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Projects/Get"}
			_, missing := interceptor.UnaryServer(ctx, &publicv1.ProjectsGetRequest{Id: "missing"}, info, handler)
			_, hidden := interceptor.UnaryServer(ctx, &publicv1.ProjectsGetRequest{Id: "hidden"}, info, handler)
			Expect(grpcstatus.Code(hidden)).To(Equal(grpcstatus.Code(missing)))
		})

		It("Allows project manager to get project memberships", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin"}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			pmInterceptor, err := NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				SetProjectMembershipMetadataFetcher(func(ctx context.Context, id string) *ObjectMetadata {
					Expect(id).To(Equal("pm-100"))
					return &ObjectMetadata{Tenant: "my-tenant", Project: "my-project"}
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": map[string]any{
					"my-tenant": map[string]any{
						"groups": []any{
							"/my-project/system:managers",
						},
					},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err = pmInterceptor.UnaryServer(
				ctx,
				publicv1.ProjectMembershipsGetRequest_builder{
					Id: "pm-100",
				}.Build(),
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Get",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Allows project manager to update project memberships", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin"}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			pmInterceptor, err := NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				SetProjectMembershipMetadataFetcher(func(ctx context.Context, id string) *ObjectMetadata {
					Expect(id).To(Equal("pm-200"))
					return &ObjectMetadata{Tenant: "my-tenant", Project: "my-project"}
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": map[string]any{
					"my-tenant": map[string]any{
						"groups": []any{
							"/my-project/system:managers",
						},
					},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err = pmInterceptor.UnaryServer(
				ctx,
				publicv1.ProjectMembershipsUpdateRequest_builder{
					Object: publicv1.ProjectMembership_builder{
						Id: "pm-200",
					}.Build(),
					UpdateMask: &fieldmaskpb.FieldMask{},
				}.Build(),
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Update",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Allows project manager to delete project memberships", func(ctx context.Context) {
			evaluator, err := newTestEvaluator().
				AddEmergencyServiceAccounts([]string{"admin"}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			pmInterceptor, err := NewGrpcAuthzInterceptor().
				SetLogger(logger).
				SetEvaluator(evaluator).
				SetProjectMembershipMetadataFetcher(func(ctx context.Context, id string) *ObjectMetadata {
					Expect(id).To(Equal("pm-300"))
					return &ObjectMetadata{Tenant: "my-tenant", Project: "my-project"}
				}).
				Build()
			Expect(err).ToNot(HaveOccurred())

			token := createKeycloakUserToken("", "my-user", jwt.MapClaims{
				"organization": map[string]any{
					"my-tenant": map[string]any{
						"groups": []any{
							"/my-project/system:managers",
						},
					},
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err = pmInterceptor.UnaryServer(
				ctx,
				publicv1.ProjectMembershipsDeleteRequest_builder{
					Id: "pm-300",
				}.Build(),
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.ProjectMemberships/Delete",
				},
				func(ctx context.Context, req any) (any, error) {
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		DescribeTable(
			"Allows tenant admin to manage catalog items",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
					"iss": testRoleIssuer, "sub": "tenant-admin",
				})
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						subject := SubjectFromContext(ctx)
						Expect(subject.User).To(Equal("my-user"))
						Expect(subject.Tenants.Finite()).To(BeTrue())
						Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
						handled = true
						return nil, nil
					},
				)
				Expect(err).ToNot(HaveOccurred())
				Expect(handled).To(BeTrue())
			},
			Entry("BareMetalInstanceCatalogItems/Create",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Create"),
			Entry("BareMetalInstanceCatalogItems/Update",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Update"),
			Entry("BareMetalInstanceCatalogItems/Delete",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Delete"),
			Entry("ClusterCatalogItems/Create",
				"/osac.public.v1.ClusterCatalogItems/Create"),
			Entry("ClusterCatalogItems/Update",
				"/osac.public.v1.ClusterCatalogItems/Update"),
			Entry("ClusterCatalogItems/Delete",
				"/osac.public.v1.ClusterCatalogItems/Delete"),
			Entry("ComputeInstanceCatalogItems/Create",
				"/osac.public.v1.ComputeInstanceCatalogItems/Create"),
			Entry("ComputeInstanceCatalogItems/Update",
				"/osac.public.v1.ComputeInstanceCatalogItems/Update"),
			Entry("ComputeInstanceCatalogItems/Delete",
				"/osac.public.v1.ComputeInstanceCatalogItems/Delete"),
		)

		DescribeTable(
			"Denies regular user from managing catalog items",
			func(ctx context.Context, method string) {
				token := createKeycloakUserToken("my-tenant", "my-user", jwt.MapClaims{
					"realm_access": map[string]any{
						"roles": []any{},
					},
				})
				ctx = withSubject(ContextWithToken(ctx, token), token)
				handled := false
				_, err := interceptor.UnaryServer(
					ctx,
					nil,
					&grpc.UnaryServerInfo{
						FullMethod: method,
					},
					func(ctx context.Context, req any) (any, error) {
						handled = true
						return nil, nil
					},
				)
				Expect(err).To(HaveOccurred())
				status, ok := grpcstatus.FromError(err)
				Expect(ok).To(BeTrue())
				Expect(status.Code()).To(Equal(grpccodes.PermissionDenied))
				Expect(status.Message()).To(Equal("permission denied"))
				Expect(handled).To(BeFalse())
			},
			Entry("BareMetalInstanceCatalogItems/Create",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Create"),
			Entry("BareMetalInstanceCatalogItems/Update",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Update"),
			Entry("BareMetalInstanceCatalogItems/Delete",
				"/osac.public.v1.BareMetalInstanceCatalogItems/Delete"),
			Entry("ClusterCatalogItems/Create",
				"/osac.public.v1.ClusterCatalogItems/Create"),
			Entry("ClusterCatalogItems/Update",
				"/osac.public.v1.ClusterCatalogItems/Update"),
			Entry("ClusterCatalogItems/Delete",
				"/osac.public.v1.ClusterCatalogItems/Delete"),
			Entry("ComputeInstanceCatalogItems/Create",
				"/osac.public.v1.ComputeInstanceCatalogItems/Create"),
			Entry("ComputeInstanceCatalogItems/Update",
				"/osac.public.v1.ComputeInstanceCatalogItems/Update"),
			Entry("ComputeInstanceCatalogItems/Delete",
				"/osac.public.v1.ComputeInstanceCatalogItems/Delete"),
		)

		It("Grants private API access to platform bindings", func(ctx context.Context) {
			token := createKeycloakUserToken(SystemTenant, "my-user", jwt.MapClaims{
				"iss": testRoleIssuer, "sub": CloudProviderAdminRole,
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.private.v1.Hubs/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.Tenants.Universal()).To(BeTrue())
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})

		It("Uses organization claim when both organization and organizations are present", func(ctx context.Context) {
			token := createKeycloakUserToken("org-tenant", "my-user", jwt.MapClaims{
				"organizations": []any{
					"orgs-tenant",
				},
			})
			ctx = withSubject(ContextWithToken(ctx, token), token)
			handled := false
			_, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{
					FullMethod: "/osac.public.v1.Clusters/Create",
				},
				func(ctx context.Context, req any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal("my-user"))
					Expect(subject.Tenants.Finite()).To(BeTrue())
					Expect(subject.Tenants.Inclusions()).To(ConsistOf("org-tenant"))
					Expect(subject.Tenants.Inclusions()).ToNot(ContainElement("orgs-tenant"))
					handled = true
					return nil, nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(handled).To(BeTrue())
		})
	})
})

var _ = Describe("Role mutation decisions in the authorization interceptor", func() {
	const homeTenant = "home-tenant"
	const targetTenant = "target-tenant"

	targetGrant := &authz.Grants{Tenant: targetTenant}
	writeDecision := &RoleMutationDecision{Grants: map[string]*authz.Grants{
		homeTenant:   {Tenant: homeTenant},
		targetTenant: targetGrant,
	}}

	DescribeTable("attaches the appropriate decision for each RPC",
		func(ctx context.Context, method string, want *RoleMutationDecision) {
			evaluator := NewMockAuthorizationEvaluator(gomock.NewController(GinkgoT()))
			evaluator.EXPECT().Evaluate(gomock.Any(), gomock.Any(), method).Return(&AuthzDecision{
				Allowed:        true,
				SubjectTenant:  homeTenant,
				SubjectTenants: []string{targetTenant},
				TenantGrants: map[string]*authz.Grants{
					homeTenant:   {Tenant: homeTenant},
					targetTenant: targetGrant,
				},
			}, nil)
			interceptor, err := NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
			Expect(err).NotTo(HaveOccurred())
			ctx = ContextWithToken(ctx, &jwt.Token{Claims: jwt.MapClaims{"preferred_username": "caller"}})
			caller := &Subject{
				User: "caller", Tenant: homeTenant, Tenants: collections.NewSet(homeTenant, targetTenant),
			}
			ctx = ContextWithSubject(ctx, caller)

			result, err := interceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method},
				func(ctx context.Context, _ any) (any, error) {
					subject := SubjectFromContext(ctx)
					Expect(subject.User).To(Equal(caller.User))
					Expect(subject.ManagedServiceAccount).To(Equal(caller.ManagedServiceAccount))
					Expect(subject.Tenant).To(Equal(homeTenant))
					Expect(subject.Tenants.Inclusions()).To(ConsistOf(targetTenant))
					decision, scoped := RoleMutationDecisionFromContext(ctx)
					Expect(scoped).To(Equal(want != nil))
					if want != nil {
						Expect(decision).To(Equal(*want))
					}
					return "handled", nil
				})
			Expect(err).NotTo(HaveOccurred())
			Expect(result).To(Equal("handled"))
			Expect(caller.Tenants.Inclusions()).To(ConsistOf(homeTenant, targetTenant))
		},
		Entry("public Role Create", publicv1.Roles_Create_FullMethodName, writeDecision),
		Entry("public Role Update", publicv1.Roles_Update_FullMethodName, writeDecision),
		Entry("private Role Create", privatev1.Roles_Create_FullMethodName, writeDecision),
		Entry("private Role Update", privatev1.Roles_Update_FullMethodName, writeDecision),
		Entry("public RoleBinding Create", publicv1.RoleBindings_Create_FullMethodName, writeDecision),
		Entry("public RoleBinding Update", publicv1.RoleBindings_Update_FullMethodName, writeDecision),
		Entry("private RoleBinding Create", privatev1.RoleBindings_Create_FullMethodName, writeDecision),
		Entry("private RoleBinding Update", privatev1.RoleBindings_Update_FullMethodName, writeDecision),
		Entry("public Role Delete", publicv1.Roles_Delete_FullMethodName, writeDecision),
		Entry("private Role Delete", privatev1.Roles_Delete_FullMethodName, writeDecision),
		Entry("public RoleBinding Delete", publicv1.RoleBindings_Delete_FullMethodName, writeDecision),
		Entry("private RoleBinding Delete", privatev1.RoleBindings_Delete_FullMethodName, writeDecision),
		Entry("read", publicv1.Roles_Get_FullMethodName, nil),
	)
})
