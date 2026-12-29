/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func computeInstanceCatalogItemWithSSHPolicy(tenant, policy string) (*privatev1.ComputeInstanceCatalogItem, error) {
	body := fmt.Sprintf(`{"metadata":{"tenant":%q},"fields":{"sshKey":%s}}`, tenant, policy)
	item := &privatev1.ComputeInstanceCatalogItem{}
	if err := protojson.Unmarshal([]byte(body), item); err != nil {
		return nil, err
	}
	return item, nil
}

func fullSecretReferencePolicyFromJSON(value string) (*privatev1.FullSecretReferenceFieldPolicy, error) {
	policy := &privatev1.FullSecretReferenceFieldPolicy{}
	if err := protojson.Unmarshal([]byte(value), policy); err != nil {
		return nil, err
	}
	return policy, nil
}

var _ = Describe("CatalogItem SSH key policy", func() {
	It("uses system-project visibility only after authorizing the protected reference", func() {
		lookupCtx := auth.ContextWithSubject(ctx, &auth.Subject{Tenants: collections.NewSet(testTenant)})
		lookupTenancy, err := auth.NewDefaultTenancyLogic().SetLogger(logger).Build()
		Expect(err).NotTo(HaveOccurred())
		secret := privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{
				Name: "catalog-protected-key", Tenant: testTenant, Project: auth.SystemProjectName,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
		}.Build()
		lookupCalled := false
		resolved, err := resolveSSHKeySecretMetadata(
			lookupCtx, testTenant,
			privatev1.SecretReference_builder{Name: "catalog-protected-key", Project: auth.SystemProjectName}.Build(),
			"fields.ssh_key",
			func() error { return nil },
			func(authorizedCtx context.Context) (*privatev1.Secret, error) {
				lookupCalled = true
				Expect(auth.HideSystemProjects(authorizedCtx)).To(BeTrue())
				visibility, visibilityErr := lookupTenancy.DetermineVisibility(authorizedCtx)
				Expect(visibilityErr).NotTo(HaveOccurred())
				Expect(visibility.IsProjectVisible(testTenant, auth.SystemProjectName)).To(BeTrue())
				Expect(visibility.IsProjectVisible(testTenant, "apps")).To(BeFalse())
				Expect(visibility.IsProjectVisible("another-tenant", auth.SystemProjectName)).To(BeFalse())
				return secret, nil
			},
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(lookupCalled).To(BeTrue())
		Expect(resolved).To(BeIdenticalTo(secret))
		Expect(auth.HideSystemProjects(lookupCtx)).To(BeTrue())
	})

	It("rejects a shared-tenant Secret selector before accessing the Secret DAO", func() {
		policy, err := fullSecretReferencePolicyFromJSON(
			`{"editable":{"defaultValue":{"name":"catalog-key","project":"apps","tenant":"shared"}}}`,
		)
		Expect(err).NotTo(HaveOccurred())

		err = validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, tenancy, referenceScope{tenant: testTenant}, policy, nil, nil)
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(status.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
	})

	It("rejects SSH key references selecting a different tenant", func() {
		secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())

		_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
			Metadata: privatev1.Metadata_builder{Name: "catalog-key", Tenant: testTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		policy, err := fullSecretReferencePolicyFromJSON(
			`{"editable":{"defaultValue":{"name":"catalog-key","tenant":"another-tenant"}}}`,
		)
		Expect(err).NotTo(HaveOccurred())

		err = validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, tenancy, referenceScope{tenant: testTenant}, policy, nil, secretsDao)
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		Expect(status.Convert(err).Message()).To(ContainSubstring("not found or is not visible"))
	})

	It("rejects fixed SSH keys on shared CatalogItems before lookup", func() {
		for _, value := range []string{
			`{"locked":{"name":"catalog-key","project":"apps"}}`,
			`{"editable":{"defaultValue":{"name":"catalog-key","project":"apps"}}}`,
		} {
			policy, err := fullSecretReferencePolicyFromJSON(value)
			Expect(err).NotTo(HaveOccurred())
			Expect(status.Code(validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, tenancy, referenceScope{tenant: auth.SharedTenant}, policy, nil, nil))).
				To(Equal(codes.InvalidArgument))
		}
	})

	It("allows a shared CatalogItem to leave the SSH key editable without a default", func() {
		policy, err := fullSecretReferencePolicyFromJSON(`{"editable":{}}`)
		Expect(err).NotTo(HaveOccurred())

		Expect(validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, tenancy, referenceScope{tenant: auth.SharedTenant}, policy, nil, nil)).
			To(Succeed())
	})

	It("denies tenant-scoped catalog writers references to protected SSH keys", func() {
		By("setting up tenant-scoped authorization and a protected SSH key")
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
			Return(collections.NewSet(testTenant), nil).AnyTimes()
		restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
			Return(testTenant, nil).AnyTimes()
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).AnyTimes()

		seedTenantProject(testTenant, "system")
		secretsDao, err := dao.NewGenericDAO[*privatev1.Secret]().
			SetLogger(logger).
			SetTenancyLogic(restrictedTenancy).
			Build()
		Expect(err).NotTo(HaveOccurred())
		_, err = secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "catalog-protected-key",
			Metadata: privatev1.Metadata_builder{
				Name: "catalog-protected-key", Tenant: testTenant, Project: "system",
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
		}.Build()).Do(ctx)
		Expect(err).NotTo(HaveOccurred())

		policy, err := fullSecretReferencePolicyFromJSON(
			`{"editable":{"defaultValue":{"name":"catalog-protected-key","project":"system"}}}`,
		)
		Expect(err).NotTo(HaveOccurred())

		By("denying a tenant-scoped writer access to the protected key")
		err = validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, restrictedTenancy, referenceScope{tenant: testTenant}, policy, nil, secretsDao)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(policy.GetEditable().GetDefaultValue().GetId()).To(BeEmpty())
		Expect(policy.GetEditable().GetDefaultValue().GetProject()).To(Equal("system"))
		By("allowing revalidation when the protected reference is unchanged")
		Expect(validateCatalogItemSSHKeyPolicyWithAuthorization(ctx, restrictedTenancy,
			referenceScope{tenant: testTenant}, policy, policy, secretsDao)).To(Succeed(),
			"revalidating the unchanged protected reference must not require a new platform grant")
		By("making public protected-key errors match unknown-key errors")
		seedTenantProject(testTenant, "apps")
		unknownPolicy, err := fullSecretReferencePolicyFromJSON(
			`{"editable":{"defaultValue":{"name":"missing-catalog-key","project":"apps"}}}`,
		)
		Expect(err).NotTo(HaveOccurred())
		publicContext := withPublicAPIView(ctx)
		unknownErr := validateCatalogItemSSHKeyPolicyWithAuthorization(publicContext, tenancy,
			referenceScope{tenant: testTenant}, unknownPolicy, nil, secretsDao)
		Expect(status.Code(unknownErr)).To(Equal(codes.NotFound))
		publicErr := validateCatalogItemSSHKeyPolicyWithAuthorization(publicContext, tenancy,
			referenceScope{tenant: testTenant}, policy, nil, nil)
		Expect(status.Code(publicErr)).To(Equal(codes.NotFound),
			"the public API must reject a protected SSH-key reference without revealing it")
		Expect(status.Convert(publicErr).Message()).To(Equal(status.Convert(unknownErr).Message()),
			"a protected target must be indistinguishable from an unknown target")
		platformAdminCtx := withPublicAPIView(auth.ContextWithSubject(ctx, &auth.Subject{
			User: "platform-admin", Tenants: auth.AllTenants,
		}))
		publicPlatformAdminErr := validateCatalogItemSSHKeyPolicyWithAuthorization(platformAdminCtx, tenancy,
			referenceScope{tenant: testTenant}, policy, nil, nil)
		Expect(status.Code(publicPlatformAdminErr)).To(Equal(codes.NotFound),
			"platform-wide authorization must not permit a public protected-key attachment")
		Expect(status.Convert(publicPlatformAdminErr).Message()).To(Equal(status.Convert(unknownErr).Message()))

		By("requiring private authorization when the protected reference changes")
		currentPolicy, err := fullSecretReferencePolicyFromJSON(
			`{"editable":{"defaultValue":{"name":"catalog-protected-key","project":"system"}}}`,
		)
		Expect(err).NotTo(HaveOccurred())
		lockedPolicy, err := fullSecretReferencePolicyFromJSON(
			`{"locked":{"name":"catalog-protected-key","project":"system"}}`,
		)
		Expect(err).NotTo(HaveOccurred())
		By("requiring private authorization when only the protected policy mode changes")
		for _, change := range []struct {
			description string
			current     *privatev1.FullSecretReferenceFieldPolicy
			candidate   *privatev1.FullSecretReferenceFieldPolicy
		}{
			{description: "locked to editable", current: lockedPolicy, candidate: currentPolicy},
			{description: "editable to locked", current: currentPolicy, candidate: lockedPolicy},
		} {
			err = authorizeProtectedCatalogItemSSHKeyPolicyChange(
				ctx, restrictedTenancy, testTenant, change.current, change.candidate,
			)
			Expect(status.Code(err)).To(Equal(codes.PermissionDenied), change.description)
		}
		publicModeChangeErr := authorizeProtectedCatalogItemSSHKeyPolicyChange(
			platformAdminCtx, tenancy, testTenant, lockedPolicy, currentPolicy,
		)
		Expect(status.Code(publicModeChangeErr)).To(Equal(codes.PermissionDenied),
			"protected policy mode changes must use the private API")
		clearedPolicy, err := fullSecretReferencePolicyFromJSON(`{"editable":{}}`)
		Expect(err).NotTo(HaveOccurred())
		err = authorizeProtectedCatalogItemSSHKeyPolicyChange(
			ctx, restrictedTenancy, testTenant, currentPolicy, clearedPolicy,
		)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		publicChangeErr := authorizeProtectedCatalogItemSSHKeyPolicyChange(
			platformAdminCtx, tenancy, testTenant, currentPolicy, clearedPolicy,
		)
		Expect(status.Code(publicChangeErr)).To(Equal(codes.PermissionDenied),
			"platform administrators must use the private API to change protected references")
	})
})
