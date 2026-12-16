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
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/anypb"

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
		cli("create", "role", "-n", name, "--title", "CLI role reader", "--description", "Reads VMs and projects",
			"--permission", "osac.public.computeinstances=get,list", "--permission", "osac.public.projects=get")
		role := fetchCreatedRole(name)
		permissions := role.GetSpec().GetPermissions()
		Expect(permissions).To(HaveLen(2))
		Expect(permissions[0].GetService()).To(Equal("osac.public.computeinstances"))
		Expect(permissions[0].GetMethods()).To(Equal([]string{"get", "list"}))
		Expect(permissions[1].GetService()).To(Equal("osac.public.projects"))
		Expect(permissions[1].GetMethods()).To(Equal([]string{"get"}))

		description := cli("describe", "role", name)
		Expect(description).To(And(ContainSubstring(role.GetId()), ContainSubstring(identity.TenantID),
			ContainSubstring("Reads VMs and projects"), ContainSubstring("osac.public.computeinstances"),
			ContainSubstring("get, list"), ContainSubstring("State:")))
		Expect(cli("describe", "roles", role.GetId())).To(ContainSubstring(role.GetId()))
		Expect(cli("describe", "role", "tenant-reader", "--tenant", "shared")).To(ContainSubstring("tenant-reader"))
		Expect(cli("get", "roles", name, "--tenant", "shared", "-o", "json")).To(MatchJSON(`[]`))

		encoded := cli("get", "roles", role.GetId(), "-o", "json")
		var wrapper anypb.Any
		Expect(protojson.Unmarshal([]byte(encoded), &wrapper)).To(Succeed())
		var listed publicv1.Role
		Expect(wrapper.UnmarshalTo(&listed)).To(Succeed())
		Expect(listed.GetId()).To(Equal(role.GetId()))

		editorPath := filepath.Join(homeDir, "role-editor.sh")
		editor := `#!/bin/sh
sed 's/"CLI role reader"/"Updated CLI role reader"/' "$1" > "$1.tmp" && mv "$1.tmp" "$1"
`
		Expect(os.WriteFile(editorPath, []byte(editor), 0700)).To(Succeed())
		_, stderr, code = tool.RunCLIWithEnv(ctx, homeDir, []string{"EDITOR=" + editorPath},
			"edit", "role", name, "-o", "json")
		Expect(code).To(Equal(0), "role edit failed: %s", stderr)
		updated, err := roles.Get(ctx, publicv1.RolesGetRequest_builder{Id: role.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetSpec().GetTitle()).To(Equal("Updated CLI role reader"))

		cli("delete", "roles", name)
		deleted, err := roles.Get(ctx, publicv1.RolesGetRequest_builder{Id: role.GetId()}.Build())
		if status.Code(err) != codes.NotFound {
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
		}

		manifestName := "cli-role-" + resourceFixtureName()
		manifestPath := filepath.Join(homeDir, "role.yaml")
		manifest := fmt.Sprintf(`"@type": type.googleapis.com/osac.public.v1.Role
metadata:
  name: %s
  tenant: shared
spec:
  title: Manifest role
`, manifestName)
		Expect(os.WriteFile(manifestPath, []byte(manifest), 0600)).To(Succeed())
		cli("create", "-f", manifestPath)
		Expect(fetchCreatedRole(manifestName).GetSpec().GetTitle()).To(Equal("Manifest role"))
	})
})
