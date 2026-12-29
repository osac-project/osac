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
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/delegation"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	v1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// Keep the transitions in one spec: switching and revocation must use the
// original provider login, and every audit assertion belongs to this run.
var _ = Describe("Delegated tenant access", Label("area:vmaas", "cli"), func() {
	It("isolates VM reads and writes across projects and tenants and audits live grant changes", func(ctx SpecContext) {
		first := createCatalogItemTenantAdminIdentityFixture(ctx)
		second := createCatalogItemTenantAdminIdentityFixture(ctx)
		template := createCatalogItemComputeInstanceProvisioningTemplateFixture(ctx, nil)
		blue, project := delegatedVM(ctx, first, template)
		red, _ := delegatedVM(ctx, first, template)
		green, otherProject := delegatedVM(ctx, second, template)
		issuer := serviceAccountKeycloakIssuer(ctx)
		primary, err := tool.keycloakUserID(ctx, adminUsername)
		Expect(err).NotTo(HaveOccurred())
		provider := delegatedLogin(ctx, adminUsername, adminsPassword)
		peer, subject := delegatedPeer(ctx)

		By("granting a viewer and retrying without duplicating the account or bindings")
		const viewer = "compute-instance-viewer"
		grants := delegatedGrants(ctx, first, issuer, project.GetId())
		original := grants(primary, viewer)
		Expect(grants(primary, viewer)).To(Equal(original))
		grants(subject, "")
		account, use, role := checkDelegatedGrants(ctx, first, project.GetId(), issuer, primary, subject)

		By("checking CLI and REST results, including totals and an out-of-scope Get")
		Expect(delegatedCLI(ctx, provider, "can-i", "list", "computeinstances", "--as-tenant", first.TenantID)).To(Equal("yes"))
		expectDelegatedCLIRead(ctx, provider, first.TenantID, blue)
		expectDelegatedCLIRead(ctx, provider, first.TenantID, blue, blue)
		admin := tool.ExternalView().AdminClient()
		filter := url.QueryEscape(fmt.Sprintf("this.id == %q || this.id == %q", blue, red))
		var page struct {
			Total int
			Items []struct{ ID string }
		}
		delegatedREST(ctx, admin, first.TenantID, "?filter="+filter+"&limit=1", http.StatusOK, &page)
		Expect(page.Total).To(Equal(1))
		Expect(page.Items).To(HaveLen(1))
		Expect(page.Items[0].ID).To(Equal(blue))
		delegatedREST(ctx, admin, first.TenantID, "/"+red, http.StatusNotFound, nil)

		By("switching tenants with the same login and independent grants")
		delegatedREST(ctx, admin, second.TenantID, "", http.StatusForbidden, nil)
		delegatedGrants(ctx, second, issuer, otherProject.GetId())(primary, viewer)
		expectDelegatedCLIRead(ctx, provider, second.TenantID, green)
		delegatedREST(ctx, admin, second.TenantID, "/"+blue, http.StatusNotFound, nil)
		expectDelegatedCLIRead(ctx, provider, first.TenantID, blue)

		bindings := v1.NewRoleBindingsClient(first.Conn)
		revoke := func(id string) {
			GinkgoHelper()
			_, err := bindings.Delete(ctx, v1.RoleBindingsDeleteRequest_builder{Id: id}.Build())
			Expect(err).NotTo(HaveOccurred())
		}
		By("requiring an editor grant for writes on the same provider connection")
		writer := v1.NewComputeInstancesClient(&delegation.Client{Conn: peer.Conn, TargetTenant: first.TenantID})
		req := delegatedVMRequest(project.GetMetadata().GetName(), template)
		_, err = writer.Create(ctx, req)
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		const editor = "compute-instance-editor"
		grants(subject, editor)
		var editorBinding string
		for _, b := range delegatedBindings(ctx, first, account) {
			if b.GetSpec().GetRole().GetName() == editor {
				editorBinding = b.GetId()
			}
		}
		Expect(editorBinding).NotTo(BeEmpty())

		By("rejecting a private image from another tenant even when referenced only by ID")
		foreign := createDiskImageFixture(ctx, second.TenantID, resourceFixtureName())
		req.GetObject().GetSpec().SetDiskImage(v1.DiskImageReference_builder{Id: foreign.GetId()}.Build())
		_, err = writer.Create(ctx, req)
		Expect(status.Code(err)).To(Equal(codes.InvalidArgument))
		Expect(status.Convert(err).Message()).To(ContainSubstring("disk_image"))

		By("creating the same VM with the shared template image, updating it and deleting it")
		req.GetObject().GetSpec().ClearDiskImage()
		checkDelegatedVMWrites(ctx, first, writer, req, account)

		By("revoking editor access without revoking viewer access or signing in again")
		revoke(editorBinding)
		_, err = writer.Delete(ctx, v1.ComputeInstancesDeleteRequest_builder{Id: blue}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))

		By("revoking one person's use, then the viewer role, without another login")
		revoke(use)
		out, stderr, code := tool.RunCLI(ctx, provider, "can-i", "list", "computeinstances", "--as-tenant", first.TenantID)
		Expect(code).To(Equal(1), stderr)
		Expect(strings.TrimSpace(out)).To(Equal("no"))
		delegatedREST(ctx, admin, first.TenantID, "", http.StatusForbidden, nil)
		expectDelegatedCLIRead(ctx, provider, second.TenantID, green)
		var got struct{ ID string }
		delegatedREST(ctx, peer.HTTPClient, first.TenantID, "/"+blue, http.StatusOK, &got)
		Expect(got.ID).To(Equal(blue))
		revoke(role)
		delegatedREST(ctx, peer.HTTPClient, first.TenantID, "/"+blue, http.StatusForbidden, nil)

		By("correlating the peer's allowed and denied reads and writes in both audit views")
		checkDelegatedAudit(ctx, first, peer.Username, issuer, subject, account)
	}, SpecTimeout(12*time.Minute))
})

func delegatedLogin(ctx context.Context, user, password string) string {
	GinkgoHelper()
	home, err := tool.NewCLIHomeDir()
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
	// Tool.LoginCLI uses --insecure, which delegated requests deliberately reject.
	args := []string{"login", "https://" + externalServiceAddr, "--flow=password", "--user=" + user, "--password=" + password}
	for _, ca := range tool.CAFiles() {
		args = append(args, "--ca-file", ca)
	}
	_, stderr, code := tool.RunCLI(ctx, home, args...)
	Expect(code).To(Equal(0), "CLI login failed: %s", stderr)
	return home
}

func delegatedCLI(ctx context.Context, home string, args ...string) string {
	GinkgoHelper()
	out, stderr, code := tool.RunCLI(ctx, home, args...)
	Expect(code).To(Equal(0), "CLI request failed: %s", stderr)
	return strings.TrimSpace(out)
}

func expectDelegatedCLIRead(ctx context.Context, home, tenant, id string, selector ...string) {
	GinkgoHelper()
	args := append([]string{"get", "computeinstances", "--as-tenant", tenant, "-o", "json"}, selector...)
	out := delegatedCLI(ctx, home, args...)
	// The CLI unwraps a single result.
	if strings.HasPrefix(out, "{") {
		out = "[" + out + "]"
	}
	var items []struct{ ID string }
	Expect(json.Unmarshal([]byte(out), &items)).To(Succeed())
	Expect(items).To(HaveLen(1))
	Expect(items[0].ID).To(Equal(id))
}

func delegatedREST(ctx context.Context, client *http.Client, tenant, suffix string, want int, into any) {
	GinkgoHelper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "/delegated/api/fulfillment/v1/compute_instances"+suffix, nil)
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set(delegation.TargetKey, tenant)
	resp, err := client.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	Expect(resp.StatusCode).To(Equal(want))
	if into != nil {
		Expect(json.NewDecoder(resp.Body).Decode(into)).To(Succeed())
	}
}

func delegatedPeer(ctx context.Context) (metadataTestIdentity, string) {
	GinkgoHelper()
	name := resourceFixtureName()
	conn := tool.InternalView().AdminConn()
	id, subject := createRoleBindingTestUser(ctx, privatev1.NewUsersClient(conn), name, privatev1.Metadata_builder{Name: name, Tenant: auth.SystemTenant}.Build())
	joinProviderAdminGroup(ctx, name, subject)
	binding, err := createUserRoleBinding(ctx, conn, auth.SystemTenant, id, auth.CloudProviderAdminRole, resourceFixtureName())
	Expect(err).NotTo(HaveOccurred())
	bindings := privatev1.NewRoleBindingsClient(conn)
	deferResourceFixtureDeletion(func(ctx context.Context) error {
		_, err := bindings.Delete(ctx, privatev1.RoleBindingsDeleteRequest_builder{Id: binding}.Build())
		return err
	}, func(ctx context.Context) (bool, error) {
		_, err := bindings.Get(ctx, privatev1.RoleBindingsGetRequest_builder{Id: binding}.Build())
		return false, err
	})
	peer, err := metadataIdentityForExistingUser(ctx, name, usersPassword, auth.SystemTenant)
	Expect(err).NotTo(HaveOccurred())
	return peer, subject
}

func delegatedVM(ctx context.Context, tenant metadataTestIdentity, template string) (string, *v1.Project) {
	GinkgoHelper()
	project := createComputeInstanceSSHKeyProjectFixture(ctx, tenant.TenantID, tenant.Conn)
	projects, err := v1.NewProjectsClient(tenant.Conn).List(ctx, v1.ProjectsListRequest_builder{
		Filter: new(fmt.Sprintf("this.metadata.name == %q", project)),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	Expect(projects.GetItems()).To(HaveLen(1))
	created, err := v1.NewComputeInstancesClient(tenant.Conn).Create(ctx, delegatedVMRequest(project, template))
	Expect(err).NotTo(HaveOccurred())
	id := created.GetObject().GetId()
	deferComputeInstanceDeletion(id, tenant.Conn)
	return id, projects.GetItems()[0]
}

func delegatedVMRequest(project, template string) *v1.ComputeInstancesCreateRequest {
	return v1.ComputeInstancesCreateRequest_builder{
		Object: v1.ComputeInstance_builder{
			Metadata: v1.Metadata_builder{Name: resourceFixtureName(), Project: project}.Build(),
			Spec: v1.ComputeInstanceSpec_builder{
				Template:    v1.ComputeInstanceTemplateReference_builder{Id: template, Tenant: auth.SharedTenant}.Build(),
				RunStrategy: new(v1.ComputeInstanceRunStrategy_COMPUTE_INSTANCE_RUN_STRATEGY_HALTED),
			}.Build(),
		}.Build(),
	}.Build()
}

func checkDelegatedVMWrites(ctx context.Context, tenant metadataTestIdentity, writer v1.ComputeInstancesClient, req *v1.ComputeInstancesCreateRequest, account string) {
	GinkgoHelper()
	// Both rejected creates used this same name. Neither may have persisted a VM.
	reader := v1.NewComputeInstancesClient(tenant.Conn)
	page, err := reader.List(ctx, v1.ComputeInstancesListRequest_builder{
		Filter: new(fmt.Sprintf("this.metadata.name == %q", req.GetObject().GetMetadata().GetName())),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	Expect(page.GetTotal()).To(BeZero())

	created, err := writer.Create(ctx, req)
	Expect(err).NotTo(HaveOccurred())
	id := created.GetObject().GetId()
	Expect(id).NotTo(BeEmpty())
	deferComputeInstanceDeletion(id, tenant.Conn)

	// Read back through the tenant API: a successful response alone does not prove persistence.
	get := v1.ComputeInstancesGetRequest_builder{Id: id}.Build()
	stored, err := reader.Get(ctx, get)
	Expect(err).NotTo(HaveOccurred())
	meta := stored.GetObject().GetMetadata()
	Expect(meta.GetTenant()).To(Equal(tenant.TenantID))
	Expect(meta.GetProject()).To(Equal(req.GetObject().GetMetadata().GetProject()))
	Expect(meta.GetCreator()).To(Equal(account))

	labels := map[string]string{"env": "test"}
	_, err = writer.Update(ctx, v1.ComputeInstancesUpdateRequest_builder{
		Object:     v1.ComputeInstance_builder{Id: id, Metadata: v1.Metadata_builder{Labels: labels}.Build()}.Build(),
		UpdateMask: catalogItemUpdateMask("metadata.labels"),
	}.Build())
	Expect(err).NotTo(HaveOccurred())
	stored, err = reader.Get(ctx, get)
	Expect(err).NotTo(HaveOccurred())
	Expect(stored.GetObject().GetMetadata().GetLabels()).To(HaveKeyWithValue("env", "test"))

	_, err = writer.Delete(ctx, v1.ComputeInstancesDeleteRequest_builder{Id: id}.Build())
	Expect(err).NotTo(HaveOccurred())
	stored, err = reader.Get(ctx, get)
	if status.Code(err) != codes.NotFound {
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.GetObject().GetMetadata().HasDeletionTimestamp()).To(BeTrue())
	}
}

// Register cleanup before the multi-step CLI command: it may have created
// the account and role even if the final use grant fails. This is a new,
// isolated tenant and we only remove bindings referring to its support account.
func delegatedGrants(ctx context.Context, tenant metadataTestIdentity, issuer, project string) func(string, string) string {
	GinkgoHelper()
	home := delegatedLogin(ctx, tenant.Username, tenant.Password)
	DeferCleanup(func(ctx context.Context) {
		accounts := v1.NewServiceAccountsClient(tenant.Conn)
		page, err := accounts.List(ctx, v1.ServiceAccountsListRequest_builder{
			Filter: new("this.metadata.name == 'provider-support'"),
		}.Build())
		Expect(err).NotTo(HaveOccurred())
		if len(page.GetItems()) == 0 {
			return
		}
		Expect(page.GetItems()).To(HaveLen(1))
		id := page.GetItems()[0].GetId()
		bindings := v1.NewRoleBindingsClient(tenant.Conn)
		for _, b := range delegatedBindings(ctx, tenant, id) {
			_, err := bindings.Delete(ctx, v1.RoleBindingsDeleteRequest_builder{Id: b.GetId()}.Build())
			Expect(status.Code(err)).To(BeElementOf(codes.OK, codes.NotFound))
		}
		Eventually(func(g Gomega) {
			list, err := bindings.List(ctx, &v1.RoleBindingsListRequest{})
			g.Expect(err).NotTo(HaveOccurred())
			for _, b := range list.GetItems() {
				g.Expect(delegatedBindingFor(b, id)).To(BeFalse())
			}
		}, time.Minute, time.Second).Should(Succeed())
		deleteServiceAccount(ctx, accounts, id)
	})
	return func(subject, role string) string {
		GinkgoHelper()
		args := []string{"create", "delegated-access", "--tenant", tenant.TenantID, "--issuer", issuer, "--subject", subject, "--project-id", project}
		if role != "" {
			args = append(args, "--role", role)
		}
		return delegatedCLI(ctx, home, args...)
	}
}

func delegatedBindingFor(b *v1.RoleBinding, id string) bool {
	spec := b.GetSpec()
	if spec.GetAccountUse().GetServiceAccount().GetId() == id {
		return true
	}
	for _, sa := range spec.GetServiceAccounts() {
		if sa.GetId() == id {
			return true
		}
	}
	return false
}

func delegatedBindings(ctx context.Context, tenant metadataTestIdentity, id string) []*v1.RoleBinding {
	GinkgoHelper()
	page, err := v1.NewRoleBindingsClient(tenant.Conn).List(ctx, &v1.RoleBindingsListRequest{})
	Expect(err).NotTo(HaveOccurred())
	var result []*v1.RoleBinding
	for _, b := range page.GetItems() {
		if delegatedBindingFor(b, id) {
			result = append(result, b)
		}
	}
	return result
}

func checkDelegatedGrants(ctx context.Context, tenant metadataTestIdentity, project, issuer, primary, peer string) (account, use, role string) {
	GinkgoHelper()
	page, err := v1.NewServiceAccountsClient(tenant.Conn).List(ctx, &v1.ServiceAccountsListRequest{})
	Expect(err).NotTo(HaveOccurred())
	Expect(page.GetItems()).To(HaveLen(1))
	sa := page.GetItems()[0]
	Expect(sa.GetMetadata().GetName()).To(Equal("provider-support"))
	Expect(sa.GetStatus().GetState()).To(Equal(v1.ServiceAccountState_SERVICE_ACCOUNT_STATE_READY))
	account = sa.GetId()
	bindings := delegatedBindings(ctx, tenant, account)
	Expect(bindings).To(HaveLen(3))
	var subjects []string
	for _, b := range bindings {
		grant := b.GetSpec().GetAccountUse()
		if grant == nil {
			Expect(b.GetSpec().GetRole().GetName()).To(Equal("compute-instance-viewer"))
			role = b.GetId()
			continue
		}
		Expect(grant.GetIssuer()).To(Equal(issuer))
		Expect(grant.GetProjects()).To(HaveLen(1))
		Expect(grant.GetProjects()[0].GetId()).To(Equal(project))
		subjects = append(subjects, grant.GetSubject())
		if grant.GetSubject() == primary {
			use = b.GetId()
		}
	}
	Expect(subjects).To(ConsistOf(primary, peer))
	Expect(role).NotTo(BeEmpty())
	return
}

func checkDelegatedAudit(ctx context.Context, tenant metadataTestIdentity, username, issuer, subject, account string) {
	GinkgoHelper()
	provider := v1.NewAuditRecordsClient(tool.ExternalView().AdminConn())
	local := v1.NewAuditRecordsClient(tenant.Conn)
	// The peer is unique to this run. Match each method independently so an
	// audit entry for one action cannot satisfy the check for another.
	check := func(action string, want ...string) {
		GinkgoHelper()
		filter := fmt.Sprintf("this.actor.on_behalf.subject == %q && this.action == %q", subject, action)
		var rows []*v1.AuditRecord
		Eventually(func(g Gomega) {
			page, err := provider.List(ctx, v1.AuditRecordsListRequest_builder{Filter: &filter}.Build())
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(page.GetTotal()).To(Equal(int32(2 * len(want))))
			rows = page.GetItems()
			g.Expect(rows).To(HaveLen(2 * len(want)))
		}, time.Minute, time.Second).Should(Succeed())
		var requests, outcomes, predicates []string
		completions := map[string]string{}
		for _, row := range rows {
			Expect(row.GetRequestId()).NotTo(BeEmpty())
			Expect(row.GetAction()).To(Equal(action))
			actor := row.GetActor().GetOnBehalf()
			Expect(actor.GetUsername()).To(Equal(username))
			Expect(actor.GetSubject()).To(Equal(subject))
			Expect(actor.GetIssuer()).To(Equal(issuer))
			if row.GetOutcome() == "PENDING" {
				requests = append(requests, row.GetRequestId())
				continue
			}
			Expect(completions).NotTo(HaveKey(row.GetRequestId()))
			completions[row.GetRequestId()] = row.GetOutcome()
			predicates = append(predicates, fmt.Sprintf("this.request_id == %q", row.GetRequestId()))
			outcomes = append(outcomes, row.GetOutcome())
			Expect(actor.GetTargetTenant()).To(Equal(tenant.TenantID))
			Expect(actor.GetEffectiveAccountId()).To(Equal(account))
		}
		Expect(outcomes).To(ConsistOf(want))
		Expect(requests).To(ConsistOf(slices.Collect(maps.Keys(completions))))
		hidden, err := local.List(ctx, v1.AuditRecordsListRequest_builder{Filter: &filter}.Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(hidden.GetTotal()).To(BeZero())
		Expect(hidden.GetItems()).To(BeEmpty())
		visible := strings.Join(predicates, " || ")
		var seen []string
		for offset := int32(0); offset < int32(len(want)); offset++ {
			page, err := local.List(ctx, v1.AuditRecordsListRequest_builder{Filter: &visible, Limit: new(int32(1)), Offset: &offset, Order: new("id asc")}.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(page.GetTotal()).To(Equal(int32(len(want))))
			Expect(page.GetItems()).To(HaveLen(1))
			row := page.GetItems()[0]
			seen = append(seen, row.GetRequestId())
			Expect(row.GetActor().GetCategory()).To(Equal("Cloud Provider Admin"))
			Expect(row.GetActor().GetOnBehalf()).To(BeNil())
			Expect(row.GetMetadata().GetCreator()).To(BeEmpty())
			Expect(row.GetMetadata().GetTenant()).To(Equal(tenant.TenantID))
			Expect(row.GetAction()).To(Equal(action))
			Expect(completions).To(HaveKeyWithValue(row.GetRequestId(), row.GetOutcome()))
		}
		Expect(seen).To(ConsistOf(requests))
	}
	check(v1.ComputeInstances_Get_FullMethodName, "OK", "PermissionDenied")
	check(v1.ComputeInstances_Create_FullMethodName, "PermissionDenied", "InvalidArgument", "OK")
	check(v1.ComputeInstances_Update_FullMethodName, "OK")
	check(v1.ComputeInstances_Delete_FullMethodName, "OK", "PermissionDenied")
}
