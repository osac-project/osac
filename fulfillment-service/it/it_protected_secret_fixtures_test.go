/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with
the License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"time"

	vaultapi "github.com/hashicorp/vault/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/vault"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

func openProtectedOffboardingVault(ctx context.Context) (*vaultapi.Client, *vault.VaultSecretStore) {
	GinkgoHelper()
	address, stop, err := startOpenBaoPortForward(ctx)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(stop)
	base, err := newOpenBaoClient(address, openBaoTLSName, tool.CaPool())
	Expect(err).NotTo(HaveOccurred())
	controller, err := newVaultControllerTokenSource()
	Expect(err).NotTo(HaveOccurred())
	store, err := vault.NewVaultSecretStore().
		SetLogger(logger).SetAddress(address).SetParentNamespace(vaultNamespace).
		SetTokenSource(&testTenantVaultTokenSource{client: base, controllerTokenSource: controller}).
		SetCaPool(tool.CaPool()).SetTLSServerName(openBaoTLSName).Build()
	Expect(err).NotTo(HaveOccurred())
	parent, err := base.Clone()
	Expect(err).NotTo(HaveOccurred())
	parent.SetNamespace(vaultNamespace)
	oauthToken, err := controller.Token(ctx)
	Expect(err).NotTo(HaveOccurred())
	login, err := parent.Logical().WriteWithContext(ctx, "auth/jwt/login", map[string]any{
		"role": "lifecycle", "jwt": oauthToken.Access,
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(login).NotTo(BeNil())
	Expect(login.Auth).NotTo(BeNil())
	Expect(login.Auth.ClientToken).NotTo(BeEmpty())
	parent.SetToken(login.Auth.ClientToken)
	return parent, store
}

func waitForProtectedTenantRemoval(ctx context.Context, tenants privatev1.TenantsClient, parent *vaultapi.Client, id, name string) {
	GinkgoHelper()
	Eventually(func(g Gomega) {
		_, err := tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: id}.Build())
		g.Expect(status.Code(err)).To(Equal(codes.NotFound))
	}, 5*time.Minute, time.Second).Should(Succeed())
	remaining, err := parent.Logical().ReadWithContext(ctx, "sys/namespaces/"+name)
	Expect(err).NotTo(HaveOccurred())
	Expect(remaining).To(BeNil(), "the namespace must be gone when the tenant disappears")
}
