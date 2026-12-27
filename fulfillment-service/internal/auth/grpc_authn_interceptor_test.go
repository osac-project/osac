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
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	. "github.com/onsi/ginkgo/v2/dsl/core"
	. "github.com/onsi/ginkgo/v2/dsl/table"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	grpcstatus "google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/authz"
	"github.com/osac-project/osac/fulfillment-service/internal/authz/catalog"
	. "github.com/osac-project/osac/fulfillment-service/internal/testing"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Authentication interceptor creation", func() {
	var ctrl *gomock.Controller

	BeforeEach(func() {
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)
	})

	It("Rejects builder without logger", func() {
		jwtValidator := NewMockJwtValidator(ctrl)
		_, err := NewGrpcAuthnInterceptor().
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).To(MatchError("logger is mandatory"))
	})

	It("Rejects builder without JWT validator", func() {
		_, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			Build()
		Expect(err).To(MatchError("JWT validator is mandatory"))
	})

	It("Can be built with valid parameters", func() {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		Expect(interceptor).ToNot(BeNil())
	})

	It("Rejects invalid anonymous method regex", func() {
		jwtValidator := NewMockJwtValidator(ctrl)
		_, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex("[invalid").
			Build()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("failed to compile anonymous method regex"))
	})
})

var _ = Describe("Authentication interceptor behaviour", func() {
	var (
		ctrl      *gomock.Controller
		issuerUrl string
	)

	BeforeEach(func() {
		// Create the mock controller:
		ctrl = gomock.NewController(GinkgoT())
		DeferCleanup(ctrl.Finish)

		// Create the issuer URL:
		issuerUrl = "https://good-issuer.example.com"
	})

	It("Rejects request without authorization header for private method", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				return nil, nil
			},
		)
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.Unauthenticated))
		Expect(status.Message()).To(Equal("method '/my_package/MyMethod' requires authentication"))
	})

	It("Rejects bad authorization type", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		bearer := MakeTokenString(issuerUrl, "Bearer", time.Minute)
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bad "+bearer))
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				return nil, nil
			},
		)
		Expect(err).To(HaveOccurred())
		status, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(status.Code()).To(Equal(grpccodes.Unauthenticated))
		Expect(status.Message()).To(Equal("authentication scheme 'Bad' is not supported"))
	})

	It("Returns token validator error as gRPC status", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		errValidation := errors.New("my reason")
		jwtValidator.EXPECT().
			Validate(gomock.Any(), gomock.Any()).
			Return(nil, errValidation)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		bearer := MakeTokenString(issuerUrl, "Bearer", time.Minute)
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+bearer))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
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
		Expect(status.Message()).To(Equal("my reason"))
		Expect(handled).To(BeFalse())
	})

	It("Stores the validated token and subject in the context", func(ctx context.Context) {
		token := MakeTokenObject(nil, jwt.MapClaims{
			"iss":                issuerUrl,
			"preferred_username": "my-user",
			"organization":       []any{"my-tenant"},
		})
		bearer := token.Raw
		jwtValidator := NewMockJwtValidator(ctrl)
		jwtValidator.EXPECT().
			Validate(gomock.Any(), bearer).
			Return(token, nil)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+bearer))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				stored := TokenFromContext(ctx)
				Expect(stored).To(BeIdenticalTo(token))
				subject := SubjectFromContext(ctx)
				Expect(subject.User).To(Equal("my-user"))
				Expect(subject.Tenant).To(Equal("my-tenant"))
				Expect(subject.Tenants.Inclusions()).To(ConsistOf("my-tenant"))
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("rejects an authenticated identity without a subject", func(ctx context.Context) {
		token := MakeTokenObject(nil, jwt.MapClaims{"iss": issuerUrl, "osac_tenant": "tenant-a"})
		validator := NewMockJwtValidator(ctrl)
		validator.EXPECT().Validate(gomock.Any(), token.Raw).Return(token, nil)
		interceptor, err := NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).Build()
		Expect(err).NotTo(HaveOccurred())
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+token.Raw))

		_, err = interceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/List"},
			func(context.Context, any) (any, error) { return nil, nil })
		Expect(err).To(HaveOccurred())
		grpcErr, ok := grpcstatus.FromError(err)
		Expect(ok).To(BeTrue())
		Expect(grpcErr.Code()).To(Equal(grpccodes.Internal))
		Expect(grpcErr.Message()).To(Equal("failed to resolve authenticated subject"))
	})

	DescribeTable("Resolves the base tenant and visibility",
		func(ctx context.Context, organization any, home string, tenants []string) {
			claims := jwt.MapClaims{"iss": issuerUrl, "username": "my-user"}
			if organization != nil {
				claims["organization"] = organization
			}
			token := MakeTokenObject(nil, claims)
			jwtValidator := NewMockJwtValidator(ctrl)
			jwtValidator.EXPECT().Validate(gomock.Any(), token.Raw).Return(token, nil)
			interceptor, err := NewGrpcAuthnInterceptor().
				SetLogger(logger).
				SetJwtValidator(jwtValidator).
				Build()
			Expect(err).ToNot(HaveOccurred())
			ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+token.Raw))
			response, err := interceptor.UnaryServer(
				ctx,
				nil,
				&grpc.UnaryServerInfo{FullMethod: "/osac.public.v1.Clusters/List"},
				func(ctx context.Context, req any) (any, error) {
					return SubjectFromContext(ctx), nil
				},
			)
			Expect(err).ToNot(HaveOccurred())
			Expect(response).To(BeAssignableToTypeOf(&Subject{}))
			subject := response.(*Subject)
			Expect(subject.User).To(Equal("my-user"))
			Expect(subject.Tenant).To(Equal(home))
			Expect(subject.Tenants.Finite()).To(BeTrue())
			Expect(subject.Tenants.Inclusions()).To(ConsistOf(tenants))
		},
		Entry("Organization object", map[string]any{"tenant-a": map[string]any{}}, "tenant-a", []string{"tenant-a"}),
		Entry("Duplicate organizations", []any{"tenant-a", "tenant-a"}, "tenant-a", []string{"tenant-a"}),
		Entry("Multiple organizations", []any{"tenant-a", "tenant-b"}, "", []string{"tenant-a", "tenant-b"}),
		Entry("No organization", nil, "", []string{}),
		Entry("Shared is not a home tenant", []any{SharedTenant}, "", []string{SharedTenant}),
	)

	DescribeTable("sets identity before authorization and applies live RoleBinding scope afterward",
		func(ctx context.Context, role, client, method string, universal, allowed, revoke bool) {
			evaluator, err := newTestEvaluator().Build()
			Expect(err).NotTo(HaveOccurred())
			loader, reads := evaluator.roleLoader, 0
			evaluator.roleLoader = func(ctx context.Context, keys []authz.RoleKey) (map[authz.RoleKey][]*privatev1.PermissionRule, error) {
				reads++
				rules, err := loader(ctx, keys)
				if revoke {
					delete(rules, authz.RoleKey{ID: humanRoleIDs[CloudProviderIDPManagerRole], Tenant: SharedTenant})
				}
				return rules, err
			}
			claims := jwt.MapClaims{
				"iss": testRoleIssuer, "sub": "subject," + role,
				"preferred_username": "caller", "organization": []any{"tenant-a"},
				"realm_access": map[string]any{"roles": []any{role}},
			}
			if revoke {
				claims["realm_access"] = map[string]any{"roles": []any{role, "tenant-admin"}}
				claims["sub"] = "subject," + role + ",tenant-admin"
			}
			if client != "" {
				claims["azp"], claims["preferred_username"] = client, "service-account-"+client
			}
			token := MakeTokenObject(nil, claims)
			validator := NewMockJwtValidator(ctrl)
			validator.EXPECT().Validate(gomock.Any(), token.Raw).Return(token, nil)
			authn, err := NewGrpcAuthnInterceptor().SetLogger(logger).SetJwtValidator(validator).
				SetSubjectResolver(evaluator).Build()
			Expect(err).NotTo(HaveOccurred())
			authzInterceptor, err := NewGrpcAuthzInterceptor().SetLogger(logger).SetEvaluator(evaluator).Build()
			Expect(err).NotTo(HaveOccurred())
			ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+token.Raw))
			_, err = authn.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method},
				func(ctx context.Context, _ any) (any, error) {
					Expect(reads).To(BeZero(), "authn must not load the caller's permission set")
					subject := SubjectFromContext(ctx)
					before := *subject
					platformClient := client == controllerClientID || client == "osac-csi-driver"
					Expect(subject.Tenants.Universal()).To(Equal(platformClient))
					if platformClient {
						Expect(subject.Tenant).To(Equal(SystemTenant))
						Expect(subject.PlatformScoped).To(BeTrue())
						Expect(subject.HomeTenant).To(Equal("tenant-a"))
					} else {
						Expect(subject.Tenant).To(Equal("tenant-a"))
						Expect(subject.Tenants.Inclusions()).To(ConsistOf("tenant-a"))
					}
					handled := false
					_, authorizeErr := authzInterceptor.UnaryServer(ctx, nil, &grpc.UnaryServerInfo{FullMethod: method},
						func(authorized context.Context, _ any) (any, error) {
							scoped := SubjectFromContext(authorized)
							Expect(scoped.User).To(Equal(subject.User))
							Expect(scoped.ManagedServiceAccount).To(Equal(subject.ManagedServiceAccount))
							Expect(scoped.ServiceAccountName).To(Equal(subject.ServiceAccountName))
							Expect(scoped.ServiceAccountID).To(Equal(subject.ServiceAccountID))
							Expect(scoped.Tenants.Universal()).To(Equal(universal))
							Expect(scoped.PlatformScoped).To(Equal(universal))
							if universal {
								Expect(scoped.HomeTenant).To(Equal("tenant-a"))
							}
							if !universal {
								Expect(scoped.Tenants.Inclusions()).To(ConsistOf("tenant-a"))
							}
							handled = true
							return nil, nil
						})
					Expect(handled).To(Equal(allowed))
					if allowed {
						Expect(authorizeErr).NotTo(HaveOccurred())
					} else {
						Expect(grpcstatus.Code(authorizeErr)).To(Equal(grpccodes.PermissionDenied))
					}
					Expect(*subject).To(Equal(before))
					return nil, nil
				})
			Expect(err).NotTo(HaveOccurred())
			Expect(reads).To(Equal(1), "authz must load its own live Role permissions")
		},
		Entry("ordinary tenant user", "", "", "/osac.public.v1.Clusters/List", false, true, false),
		Entry("platform administrator", CloudProviderAdminRole, "", "/osac.private.v1.Hubs/List", true, true, false),
		Entry("controller client", "", controllerClientID, "/osac.private.v1.Hubs/List", true, true, false),
		Entry("platform CSI", "osac-csi-driver", "osac-csi-driver", "/osac.private.v1.Volumes/List", true, true, false),
		Entry("provider IdP grant", CloudProviderIDPManagerRole, "", "/osac.public.v1.IdentityProviders/List", true, true, false),
		Entry("provider IdP unrelated method", CloudProviderIDPManagerRole, "", "/osac.public.v1.ComputeInstances/List", false, false, false),
		Entry("provider grant revoked after authn", CloudProviderIDPManagerRole, "", "/osac.public.v1.IdentityProviders/List", false, true, true),
	)

	It("Doesn't require authorization header for anonymous method", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(`^/my_package/.*$`).
			Build()
		Expect(err).ToNot(HaveOccurred())
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("Ignores invalid token for anonymous method", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(`^/my_package/.*$`).
			Build()
		Expect(err).ToNot(HaveOccurred())
		bearer := MakeTokenString(issuerUrl, "Bearer", -time.Minute)
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+bearer))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				stored := TokenFromContext(ctx)
				Expect(stored).To(BeNil())
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("Ignores valid token for anonymous method", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(`^/my_package/.*$`).
			Build()
		Expect(err).ToNot(HaveOccurred())
		token := MakeTokenObject(nil, jwt.MapClaims{
			"iss":                issuerUrl,
			"sub":                "user-123",
			"preferred_username": "my-user",
			"organization":       []any{"my-tenant"},
		})
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+token.Raw))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				stored := TokenFromContext(ctx)
				Expect(stored).To(BeNil())
				subject, ok := SubjectFromContextOK(ctx)
				Expect(ok).To(BeTrue())
				Expect(subject).To(BeIdenticalTo(Guest))
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("Ignores non-JWT authorization header for anonymous method", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(`^/my_package/.*$`).
			Build()
		Expect(err).ToNot(HaveOccurred())
		// JWE tokens have 5 dot-separated segments, which the JWT parser rejects.
		// Anonymous methods must pass through regardless.
		jweTicket := "header.key.iv.ciphertext.tag"
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(Authorization, "Bearer "+jweTicket))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				stored := TokenFromContext(ctx)
				Expect(stored).To(BeNil())
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("Requires authorization header for gRPC reflection", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(catalog.AnonymousMethodRegex()).
			Build()
		Expect(err).ToNot(HaveOccurred())
		handled := false
		_, err = interceptor.UnaryServer(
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

	It("Combines multiple anonymous method patterns", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			AddAnonymousMethodRegex(`^/my_package/.*$`).
			AddAnonymousMethodRegex(`^/your_package/.*$`).
			Build()
		Expect(err).ToNot(HaveOccurred())
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
		handled = false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/your_package/YourMethod",
			},
			func(ctx context.Context, req any) (any, error) {
				handled = true
				return nil, nil
			},
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(handled).To(BeTrue())
	})

	It("Rejects multiple authorization headers", func(ctx context.Context) {
		jwtValidator := NewMockJwtValidator(ctrl)
		interceptor, err := NewGrpcAuthnInterceptor().
			SetLogger(logger).
			SetJwtValidator(jwtValidator).
			Build()
		Expect(err).ToNot(HaveOccurred())
		ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(
			Authorization, "Bearer token1",
			Authorization, "Bearer token2",
		))
		handled := false
		_, err = interceptor.UnaryServer(
			ctx,
			nil,
			&grpc.UnaryServerInfo{
				FullMethod: "/my_package/MyMethod",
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
		Expect(status.Message()).To(ContainSubstring("at most one"))
		Expect(handled).To(BeFalse())
	})
})
