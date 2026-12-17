/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package it

import (
	"context"
	"fmt"
	"os"
	"regexp"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("CLI role-binding lifecycle", Label("cli", "role-bindings", "area:core"), Serial, func() {
	It("uses saved and explicit scope to manage bindings", func(ctx context.Context) {
		identity := createCatalogItemTenantAdminIdentityFixture(ctx)
		savedProject := createCatalogItemProjectFixture(ctx, identity.TenantID)
		explicitProject := createCatalogItemProjectFixture(ctx, identity.TenantID)
		adminConn := tool.InternalView().AdminConn()
		adminBindings := privatev1.NewRoleBindingsClient(adminConn)
		bindings := publicv1.NewRoleBindingsClient(identity.Conn)
		userName := resourceFixtureName()
		userID, _ := createRoleBindingTestUser(ctx, privatev1.NewUsersClient(adminConn), userName,
			privatev1.Metadata_builder{Name: userName, Tenant: identity.TenantID}.Build())

		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, homeDir, identity.Username, identity.Password)
		Expect(code).To(Equal(0), "CLI login failed: %s", stderr)

		for _, selection := range [][]string{{"tenant", identity.TenantID}, {"project", savedProject}} {
			_, stderr, code = tool.RunCLI(ctx, homeDir, selection...)
			Expect(code).To(Equal(0), "CLI could not save %s: %s", selection[0], stderr)
		}
		const roleName = "tenant-idp-manager"

		findBinding := func(name string) *publicv1.RoleBinding {
			GinkgoHelper()
			response, err := bindings.List(ctx, publicv1.RoleBindingsListRequest_builder{
				Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(1))
			binding := response.GetItems()[0]
			deferResourceFixtureDeletion(func(cleanupCtx context.Context) error {
				_, err := adminBindings.Delete(cleanupCtx, privatev1.RoleBindingsDeleteRequest_builder{
					Id: binding.GetId(),
				}.Build())
				return err
			}, nil)
			return binding
		}

		name := resourceFixtureName()
		output, stderr, code := tool.RunCLI(ctx, homeDir, "create", "rolebinding", "-n", name,
			"--role", roleName, "--user", userName)
		Expect(code).To(Equal(0), "RoleBinding create failed: %s", stderr)
		binding := findBinding(name)
		Expect(output).To(ContainSubstring(binding.GetId()))
		Expect(binding.GetMetadata().GetTenant()).To(Equal(identity.TenantID))
		Expect(binding.GetMetadata().GetProject()).To(Equal(savedProject))
		Expect(binding.GetSpec().GetRole().GetName()).To(Equal(roleName))
		Expect(binding.GetSpec().GetRole().GetTenant()).To(Equal("shared"))
		Expect(binding.GetSpec().GetUsers()).To(HaveLen(1))
		Expect(binding.GetSpec().GetUsers()[0].GetId()).To(Equal(userID))

		output, stderr, code = tool.RunCLI(ctx, homeDir, "describe", "rolebindings", name)
		Expect(code).To(Equal(0), "RoleBinding describe failed: %s", stderr)
		Expect(output).To(And(ContainSubstring(name), ContainSubstring(roleName),
			ContainSubstring(identity.TenantID), ContainSubstring(savedProject),
			MatchRegexp(`(?m)^Users: +`+regexp.QuoteMeta(userName)+`$`)))
		_, stderr, code = tool.RunCLI(ctx, homeDir, "--project", explicitProject, "describe", "rolebinding", name)
		Expect(code).NotTo(Equal(0), "override project should hide the binding")
		Expect(stderr).To(ContainSubstring("not found"))

		foreignName := resourceFixtureName()
		_, stderr, code = tool.RunCLI(ctx, homeDir, "--tenant", "development", "--project=", "create", "rolebinding",
			"--name", foreignName, "--role", roleName, "--user-id", userID)
		Expect(code).NotTo(Equal(0), "tenant CLI must reject foreign binding creates")
		Expect(stderr).To(ContainSubstring("PermissionDenied"))
		response, err := adminBindings.List(ctx, privatev1.RoleBindingsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.name == %q", foreignName)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetItems()).To(BeEmpty())
	})
})
