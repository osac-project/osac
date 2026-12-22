/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package servers

import (
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.uber.org/mock/gomock"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/collections"
	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("ComputeInstance SSH key reference", func() {
	current := func() *privatev1.ComputeInstance {
		return privatev1.ComputeInstance_builder{
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "key-a", Name: "first", Project: "apps"}.Build(),
			}.Build(),
		}.Build()
	}

	It("rejects changing an existing reference", func() {
		candidate := privatev1.ComputeInstance_builder{
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "key-b", Name: "second"}.Build(),
			}.Build(),
		}.Build()

		err := validateComputeInstanceImmutability(current(), candidate, &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("ssh_key is immutable"))
	})

	It("accepts an existing reference supplied by ID and restores its canonical form", func() {
		candidate := privatev1.ComputeInstance_builder{
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "key-a", Project: "apps"}.Build(),
			}.Build(),
		}.Build()

		err := validateComputeInstanceImmutability(current(), candidate, &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(candidate.GetSpec().GetSshKey().GetId()).To(Equal("key-a"))
		Expect(candidate.GetSpec().GetSshKey().GetName()).To(Equal("first"))
		Expect(candidate.GetSpec().GetSshKey().GetProject()).To(Equal("apps"))
	})

	It("rejects an existing named-project reference when its project is omitted", func() {
		candidate := privatev1.ComputeInstance_builder{
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "key-a"}.Build(),
			}.Build(),
		}.Build()

		err := validateComputeInstanceImmutability(current(), candidate, &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}})
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("ssh_key is immutable"))
	})

	It("accepts an existing reference supplied by name and restores its canonical form", func() {
		candidate := privatev1.ComputeInstance_builder{
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Name: "first", Project: "apps"}.Build(),
			}.Build(),
		}.Build()

		err := validateComputeInstanceImmutability(current(), candidate, &fieldmaskpb.FieldMask{Paths: []string{"spec.ssh_key"}})
		Expect(err).ToNot(HaveOccurred())
		Expect(candidate.GetSpec().GetSshKey().GetId()).To(Equal("key-a"))
		Expect(candidate.GetSpec().GetSshKey().GetName()).To(Equal("first"))
		Expect(candidate.GetSpec().GetSshKey().GetProject()).To(Equal("apps"))
	})
})

var _ = Describe("ComputeInstance SSH key validation", func() {
	It("returns the canonical reference and key data for reuse by another handler", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		publicKey := []byte(testSSHPublicKey)
		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "reusable-key",
			Metadata: privatev1.Metadata_builder{
				Name:   "reusable",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data: map[string][]byte{"public_key": publicKey},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		resolved, err := resolveTenantScopedSSHKeyWithAuthorization(
			ctx,
			logger,
			server.secretsDao,
			nil,
			server.tenancyLogic,
			testTenant,
			privatev1.SecretReference_builder{Name: "reusable"}.Build(),
			"ssh_key",
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved.reference.GetId()).To(Equal("reusable-key"))
		Expect(resolved.reference.GetName()).To(Equal("reusable"))
		Expect(resolved.publicKey).To(Equal(publicKey))
	})

	It("denies a tenant-scoped writer access to a protected system-project SSH key", func() {
		restrictedTenancy := auth.NewMockTenancyLogic(ctrl)
		restrictedTenancy.EXPECT().DetermineAssignableTenants(gomock.Any()).
			Return(collections.NewSet(testTenant), nil).AnyTimes()
		restrictedTenancy.EXPECT().DetermineDefaultTenant(gomock.Any()).
			Return(testTenant, nil).AnyTimes()
		restrictedTenancy.EXPECT().DetermineVisibility(gomock.Any()).
			Return(auth.TotalVisibility(), nil).AnyTimes()

		mockStore := vault.NewMockSecretStore(ctrl)
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(restrictedTenancy).
			SetSecretStore(mockStore).
			Build()
		Expect(err).ToNot(HaveOccurred())
		seedTenantProject(testTenant, "system")

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "protected-ssh-key",
			Metadata: privatev1.Metadata_builder{
				Name:    "protected-ssh-key",
				Tenant:  testTenant,
				Project: "system",
			}.Build(),
			Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{
					Name: "protected-ssh-key", Project: "system",
				}.Build(),
			}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(instance.GetSpec().GetSshKey().GetId()).To(BeEmpty())
		Expect(instance.GetSpec().GetSshKey().GetName()).To(Equal("protected-ssh-key"))
		Expect(instance.GetSpec().GetSshKey().GetProject()).To(Equal("system"))
	})

	It("resolves a same-owner protected system-project SSH key for a platform writer", func() {
		mockStore := vault.NewMockSecretStore(ctrl)
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetSecretStore(mockStore).
			Build()
		Expect(err).ToNot(HaveOccurred())
		seedTenantProject(testTenant, "system")

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "platform-protected-ssh-key",
			Metadata: privatev1.Metadata_builder{
				Name:    "platform-protected-ssh-key",
				Tenant:  testTenant,
				Project: "system",
			}.Build(),
			Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		mockStore.EXPECT().Fetch(gomock.Any(), testTenant, "system", "platform-protected-ssh-key").
			Return(map[string][]byte{"public_key": []byte(testSSHPublicKey)}, nil)

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{
					Name: "platform-protected-ssh-key", Project: "system",
				}.Build(),
			}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(err).ToNot(HaveOccurred())
		Expect(instance.GetSpec().GetSshKey().GetId()).To(Equal("platform-protected-ssh-key"))
		Expect(instance.GetSpec().GetSshKey().GetProject()).To(Equal("system"))
	})

	It("does not let a controller write a protected system-project SSH-key reference", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetSecretStore(vault.NewMockSecretStore(ctrl)).
			Build()
		Expect(err).ToNot(HaveOccurred())
		seedTenantProject(testTenant, "system")

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "controller-protected-ssh-key",
			Metadata: privatev1.Metadata_builder{
				Name:    "controller-protected-ssh-key",
				Tenant:  testTenant,
				Project: "system",
			}.Build(),
			Type:    privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		controllerCtx := auth.ContextWithSubject(ctx, &auth.Subject{
			User: "service-account-osac-controller", Tenants: auth.AllTenants,
		})
		controllerCtx = auth.ContextWithAuthenticationMethod(controllerCtx, "serviceaccount")
		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{
					Name: "controller-protected-ssh-key", Project: "system",
				}.Build(),
			}.Build(),
		}.Build()

		err = server.validateSshPublicKey(controllerCtx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(instance.GetSpec().GetSshKey().GetId()).To(BeEmpty())
	})

	It("rejects SSH key data with invalid OpenSSH syntax", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:       "invalid-key",
			Metadata: privatev1.Metadata_builder{Name: "invalid-key", Tenant: testTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"public_key": []byte("not-an-ssh-key")},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		_, err = resolveTenantScopedSSHKeyWithAuthorization(
			ctx,
			logger,
			server.secretsDao,
			nil,
			server.tenancyLogic,
			testTenant,
			privatev1.SecretReference_builder{Id: "invalid-key"}.Build(),
			"ssh_key",
		)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("invalid SSH public key"))
	})

	It("canonicalizes a tenant-scoped Secret reference by name", func() {
		mockStore := vault.NewMockSecretStore(ctrl)
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetSecretStore(mockStore).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "compute-key",
			Metadata: privatev1.Metadata_builder{
				Name:   "login",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			// This Secret already has a public_key, so validation can use it directly.
			Data: map[string][]byte{"public_key": []byte(testSSHPublicKey)},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec:     privatev1.ComputeInstanceSpec_builder{SshKey: privatev1.SecretReference_builder{Name: "login"}.Build()}.Build(),
		}.Build()
		Expect(server.validateSshPublicKey(ctx, instance, nil)).ToNot(HaveOccurred())
		Expect(instance.GetSpec().GetSshKey().GetId()).To(Equal("compute-key"))
		Expect(instance.GetSpec().GetSshKey().GetName()).To(Equal("login"))
	})

	It("returns public key data from Vault-backed SSH keys", func() {
		mockStore := vault.NewMockSecretStore(ctrl)
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetSecretStore(mockStore).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "vault-compute-key",
			Metadata: privatev1.Metadata_builder{
				Name:   "vault-login",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			// This Secret has no public_key data, so validation fetches the key from the mock Vault store.
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		fetch := mockStore.EXPECT().
			Fetch(gomock.Any(), testTenant, "", "vault-login")
		// The mock Vault returns a public_key, so validation succeeds.
		fetch.Return(map[string][]byte{"public_key": []byte(testSSHPublicKey)}, nil)

		resolved, err := resolveTenantScopedSSHKeyWithAuthorization(
			ctx,
			logger,
			server.secretsDao,
			mockStore,
			server.tenancyLogic,
			testTenant,
			privatev1.SecretReference_builder{Id: "vault-compute-key"}.Build(),
			"ssh_key",
		)
		Expect(err).ToNot(HaveOccurred())
		Expect(resolved.reference.GetId()).To(Equal("vault-compute-key"))
		Expect(resolved.publicKey).To(Equal([]byte(testSSHPublicKey)))
	})

	It("returns Internal when Vault-backed SSH key data cannot be fetched", func() {
		mockStore := vault.NewMockSecretStore(ctrl)
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			SetSecretStore(mockStore).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "unavailable-vault-key",
			Metadata: privatev1.Metadata_builder{
				Name:   "unavailable-login",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			// This Secret has no public_key data, so validation fetches the key from the mock Vault store.
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		fetch := mockStore.EXPECT().
			Fetch(gomock.Any(), testTenant, "", "unavailable-login")
		// The mock Vault returns an error, so validation returns Internal.
		fetch.Return(nil, errors.New("vault unavailable"))

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "unavailable-vault-key"}.Build(),
			}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.Internal))
		Expect(status.Convert(err).Message()).To(ContainSubstring("failed to resolve ssh key reference"))
	})

	It("returns Internal when Vault-backed SSH key data has no configured store", func() {
		// This server has no SecretStore, so it cannot fetch a key from Vault.
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id: "unconfigured-vault-key",
			Metadata: privatev1.Metadata_builder{
				Name:   "unconfigured-login",
				Tenant: testTenant,
			}.Build(),
			Type: privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			// Mark the Secret as Vault-backed.
			Backend: privatev1.SecretBackend_SECRET_BACKEND_VAULT,
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "unconfigured-vault-key"}.Build(),
			}.Build(),
		}.Build()
		// Validation returns Internal because no SecretStore is configured to fetch the key.
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.Internal))
		Expect(status.Convert(err).Message()).To(ContainSubstring("failed to resolve ssh key reference"))
	})

	It("rejects a Secret with the wrong type", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:       "opaque-secret",
			Metadata: privatev1.Metadata_builder{Name: "opaque", Tenant: testTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_VALUE,
			Data:     map[string][]byte{"value": []byte("not-an-ssh-key")},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "opaque-secret"}.Build(),
			}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("expected SECRET_TYPE_SSH_PUBLIC_KEY"))
	})

	It("rejects an SSH public key Secret without public_key data", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:       "missing-public-key",
			Metadata: privatev1.Metadata_builder{Name: "missing-public-key", Tenant: testTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"other": []byte("value")},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey: privatev1.SecretReference_builder{Id: "missing-public-key"}.Build(),
			}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("public_key"))
	})

	It("rejects SSH public key Secrets for Windows disk images", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		_, err = server.secretsDao.Create().SetObject(privatev1.Secret_builder{
			Id:       "windows-key",
			Metadata: privatev1.Metadata_builder{Name: "windows-login", Tenant: testTenant}.Build(),
			Type:     privatev1.SecretType_SECRET_TYPE_SSH_PUBLIC_KEY,
			Data:     map[string][]byte{"public_key": []byte(testSSHPublicKey)},
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())
		_, err = server.diskImagesDao.Create().SetObject(privatev1.DiskImage_builder{
			Id:       "windows-image",
			Metadata: privatev1.Metadata_builder{Name: "windows-image", Tenant: testTenant}.Build(),
			Spec: privatev1.DiskImageSpec_builder{
				GuestOsFamily: privatev1.GuestOSFamily_GUEST_OS_FAMILY_WINDOWS,
			}.Build(),
		}.Build()).Do(ctx)
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec: privatev1.ComputeInstanceSpec_builder{
				SshKey:    privatev1.SecretReference_builder{Id: "windows-key"}.Build(),
				DiskImage: privatev1.DiskImageReference_builder{Id: "windows-image"}.Build(),
			}.Build(),
		}.Build()
		image, _, imageErr := server.validateDiskImage(ctx, instance)
		Expect(imageErr).ToNot(HaveOccurred())
		err = server.validateSshPublicKey(ctx, instance, image)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(Equal("SSH key injection is not supported for Windows instances"))
	})

	It("rejects an empty reference", func() {
		server, err := NewPrivateComputeInstancesServer().
			SetLogger(logger).
			SetAttributionLogic(attribution).
			SetTenancyLogic(tenancy).
			Build()
		Expect(err).ToNot(HaveOccurred())

		instance := privatev1.ComputeInstance_builder{
			Metadata: privatev1.Metadata_builder{Tenant: testTenant}.Build(),
			Spec:     privatev1.ComputeInstanceSpec_builder{SshKey: privatev1.SecretReference_builder{}.Build()}.Build(),
		}.Build()
		err = server.validateSshPublicKey(ctx, instance, nil)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
	})
})
