/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific
language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"fmt"
	"os"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

var _ = Describe("CLI role lifecycle", Label("cli", "role-cli", "area:core"), func() {
	It("manages tenant roles with a saved project", func(ctx context.Context) {
		identity := createCatalogItemTenantAdminIdentityFixture(ctx)
		project := createCatalogItemProjectFixture(ctx, identity.TenantID)
		roles := publicv1.NewRolesClient(identity.Conn)

		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, code := tool.LoginCLI(ctx, homeDir, identity.Username, identity.Password)
		Expect(code).To(Equal(0), "CLI login failed: %s", stderr)
		cli := func(args ...string) string {
			GinkgoHelper()
			output, stderr, code := tool.RunCLI(ctx, homeDir, args...)
			Expect(code).To(Equal(0), "osac %s failed: %s", strings.Join(args, " "), stderr)
			return output
		}
		cli("tenant", identity.TenantID)
		cli("project", project)

		fetchCreatedRole := func(name string) *publicv1.Role {
			GinkgoHelper()
			response, err := roles.List(ctx, publicv1.RolesListRequest_builder{
				Filter: new(fmt.Sprintf("this.metadata.name == %q", name)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			Expect(response.GetItems()).To(HaveLen(1))
			role := response.GetItems()[0]
			DeferCleanup(func(cleanupCtx context.Context) {
				response, err := roles.Get(cleanupCtx, publicv1.RolesGetRequest_builder{Id: role.GetId()}.Build())
				if status.Code(err) == codes.NotFound {
					return
				}
				Expect(err).ToNot(HaveOccurred())
				if !response.GetObject().GetMetadata().HasDeletionTimestamp() {
					_, err = roles.Delete(cleanupCtx, publicv1.RolesDeleteRequest_builder{Id: role.GetId()}.Build())
					Expect(err).ToNot(HaveOccurred())
				}
			})
			Expect(role.GetMetadata().GetTenant()).To(Equal(identity.TenantID))
			Expect(role.GetMetadata().GetProject()).To(BeEmpty())
			return role
		}

		name := "cli-role-" + resourceFixtureName()
		cli("create", "role", "-n", name, "--title", "CLI role reader", "--description", "Reads VMs and clusters",
			"--permission", "osac.public.computeinstances=get,list", "--permission", "osac.public.clusters=get")
		role := fetchCreatedRole(name)
		permissions := role.GetSpec().GetPermissions()
		Expect(permissions).To(HaveLen(2))
		Expect(permissions[0].GetService()).To(Equal("osac.public.computeinstances"))
		Expect(permissions[0].GetMethods()).To(Equal([]string{"get", "list"}))
		Expect(permissions[1].GetService()).To(Equal("osac.public.clusters"))
		Expect(permissions[1].GetMethods()).To(Equal([]string{"get"}))

		description := cli("describe", "role", name)
		Expect(description).To(And(ContainSubstring(role.GetId()), ContainSubstring(identity.TenantID),
			ContainSubstring("Reads VMs and clusters"), ContainSubstring("osac.public.computeinstances"),
			ContainSubstring("osac.public.clusters"),
			ContainSubstring("get, list"), ContainSubstring("State:")))
		Expect(cli("describe", "roles", role.GetId())).To(ContainSubstring(role.GetId()))
		Expect(cli("describe", "role", "tenant-reader", "--tenant", "shared")).To(ContainSubstring("tenant-reader"))
	})
})
