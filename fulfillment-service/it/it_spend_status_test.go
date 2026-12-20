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
	"net/http"
	"os"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// The dev deployment configures no billing provider, so these specs exercise disabled mode end to end: the answer
// is UNKNOWN with a reason and never a synthesized balance. A funded or depleted answer needs a provider, and the
// configured specs that stand one up live with the rest of the billing-configured fixtures.
var _ = Describe("Spend status", Label("area:metering", "billing"), func() {
	// newTenant creates a tenant the read can address. The read takes a tenant name, not an id, so the generated
	// name is returned.
	newTenant := func(ctx context.Context) string {
		GinkgoHelper()
		name := "spend-status-" + uuid.New()
		tenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		id := createTenant(ctx, tenants, name)
		DeferCleanup(func(cleanupCtx context.Context) {
			deleteTenant(cleanupCtx, tenants, privatev1.NewProjectsClient(tool.InternalView().AdminConn()), id, name)
		})
		return name
	}

	// expectUnknownSpendStatus asserts the disabled answer: state UNKNOWN with a reason, no funding mode, and no
	// balance. Unknown is never reported as zero.
	expectUnknownSpendStatus := func(tenant string, spendStatus *publicv1.SpendStatus) {
		GinkgoHelper()
		Expect(spendStatus.GetTenant()).To(Equal(tenant))
		Expect(spendStatus.GetScope()).To(Equal(publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_TENANT))
		Expect(spendStatus.GetStatus()).To(Equal(publicv1.SpendState_SPEND_STATE_UNKNOWN))
		// The reason distinguishes a deployment without a provider from a tenant without a billing assignment; both
		// mean there is no address to read funds from.
		Expect(spendStatus.GetUnknownReason()).To(BeElementOf(
			publicv1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NOT_CONFIGURED,
			publicv1.SpendUnknownReason_SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT,
		))
		Expect(spendStatus.GetFundingMode()).To(Equal(publicv1.SpendFundingMode_SPEND_FUNDING_MODE_UNSPECIFIED))
		Expect(spendStatus.GetBalance()).To(BeNil(), "unknown must not be reported as a zero balance")
		Expect(spendStatus.GetProvisioningEligibility()).To(Equal(
			publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN))
	}

	// expectSpendStatusReason asserts err carries the given code and the stable reason in its ErrorInfo detail.
	expectSpendStatusReason := func(err error, code codes.Code, reason string) {
		GinkgoHelper()
		st, ok := status.FromError(err)
		Expect(ok).To(BeTrue(), "error was %v", err)
		Expect(st.Code()).To(Equal(code), "error was %v", err)
		reasons := make([]string, 0, len(st.Details()))
		for _, detail := range st.Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok {
				reasons = append(reasons, info.GetReason())
			}
		}
		Expect(reasons).To(ContainElement(reason), "error was %v", err)
	}

	It("serves a tenant admin their own tenant and hides every other one", func(ctx context.Context) {
		tenantAdmin := createCatalogItemTenantAdminIdentityFixture(ctx)
		other := newTenant(ctx)
		client := publicv1.NewSpendStatusesClient(tenantAdmin.Conn)

		response, err := client.Get(ctx, publicv1.SpendStatusesGetRequest_builder{
			Tenant: tenantAdmin.TenantID,
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		expectUnknownSpendStatus(tenantAdmin.TenantID, response.GetStatus())

		// A tenant admin holds no total visibility, so a tenant they cannot see is not found, whatever its state.
		for _, tenant := range []string{other, "shared", "system", "no-such-tenant-" + uuid.New()} {
			_, err := client.Get(ctx, publicv1.SpendStatusesGetRequest_builder{Tenant: tenant}.Build())
			Expect(status.Code(err)).To(Equal(codes.NotFound), "tenant %q", tenant)
		}
	})

	It("serves platform administrators any tenant", func(ctx context.Context) {
		first := newTenant(ctx)
		second := newTenant(ctx)
		client := publicv1.NewSpendStatusesClient(tool.ExternalView().AdminConn())
		for _, name := range []string{first, second} {
			response, err := client.Get(ctx, publicv1.SpendStatusesGetRequest_builder{Tenant: name}.Build())
			Expect(err).ToNot(HaveOccurred(), "tenant %q", name)
			expectUnknownSpendStatus(name, response.GetStatus())
		}
	})

	It("rejects project scope with a stable reason", func(ctx context.Context) {
		tenantAdmin := createCatalogItemTenantAdminIdentityFixture(ctx)
		client := publicv1.NewSpendStatusesClient(tenantAdmin.Conn)
		_, err := client.Get(ctx, publicv1.SpendStatusesGetRequest_builder{
			Tenant: tenantAdmin.TenantID,
			Scope:  publicv1.SpendStatusScope_SPEND_STATUS_SCOPE_PROJECT,
		}.Build())
		expectSpendStatusReason(err, codes.InvalidArgument, "SPEND_STATUS_PROJECT_SCOPE_UNSUPPORTED")
	})

	It("serves the public REST route to the tenant admin and hides foreign tenants", func(ctx context.Context) {
		tenantAdmin := createCatalogItemTenantAdminIdentityFixture(ctx)
		other := newTenant(ctx)

		code, body := quotaRESTRequest(ctx, tenantAdmin.HTTPClient, http.MethodGet,
			"/api/fulfillment/v1/spend_status/"+tenantAdmin.TenantID, nil)
		Expect(code).To(Equal(http.StatusOK), "response: %v", body)
		Expect(body).To(HaveKeyWithValue("tenant", tenantAdmin.TenantID))
		Expect(body).To(HaveKeyWithValue("scope", "SPEND_STATUS_SCOPE_TENANT"))
		Expect(body).To(HaveKeyWithValue("status", "SPEND_STATE_UNKNOWN"))
		Expect(body["unknown_reason"]).To(BeElementOf(
			"SPEND_UNKNOWN_REASON_NOT_CONFIGURED",
			"SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT",
		))
		Expect(body).ToNot(HaveKey("balance"))

		code, _ = quotaRESTRequest(ctx, tenantAdmin.HTTPClient, http.MethodGet,
			"/api/fulfillment/v1/spend_status/"+other, nil)
		Expect(code).To(Equal(http.StatusNotFound))
	})

	It("prints the status through the tenant admin CLI", func(ctx context.Context) {
		tenantAdmin := createCatalogItemTenantAdminIdentityFixture(ctx)
		home, err := tool.NewCLIHomeDir()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		_, stderr, exitCode := tool.LoginCLI(ctx, home, tenantAdmin.Username, tenantAdmin.Password)
		Expect(exitCode).To(Equal(0), "login: %s", stderr)

		// The tenant is passed explicitly, so the command does not depend on a selected-tenant setting.
		stdout, stderr, exitCode := tool.RunCLI(ctx, home, "get", "spendstatus", tenantAdmin.TenantID, "-o", "json")
		Expect(exitCode).To(Equal(0), "stderr: %s", stderr)
		printed := map[string]any{}
		Expect(json.Unmarshal([]byte(stdout), &printed)).To(Succeed(), "stdout: %s", stdout)
		Expect(printed).To(HaveKeyWithValue("tenant", tenantAdmin.TenantID))
		Expect(printed).To(HaveKeyWithValue("status", "SPEND_STATE_UNKNOWN"))

		table, stderr, exitCode := tool.RunCLI(ctx, home, "get", "spendstatus", tenantAdmin.TenantID, "-o", "table")
		Expect(exitCode).To(Equal(0), "stderr: %s", stderr)
		Expect(table).To(ContainSubstring(tenantAdmin.TenantID))
		Expect(table).To(ContainSubstring("UNKNOWN"))
	})

	It("serves the private route to platform administrators", func(ctx context.Context) {
		tenant := newTenant(ctx)
		// The private billing surface stays admin-only; the tenant admin grant covers the public route only.
		client := privatev1.NewSpendStatusesClient(tool.InternalView().AdminConn())
		response, err := client.Get(ctx, privatev1.SpendStatusesGetRequest_builder{Tenant: tenant}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(response.GetStatus().GetTenant()).To(Equal(tenant))
		Expect(response.GetStatus().GetStatus()).To(Equal(privatev1.SpendState_SPEND_STATE_UNKNOWN))
		Expect(response.GetStatus().GetBalance()).To(BeNil())
	})
})
