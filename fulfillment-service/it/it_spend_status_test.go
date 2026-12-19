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
	"net/http"
	"os"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingstub"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
)

// The dev deployment configures no billing provider, so these specs exercise disabled mode end to end: the answer
// is UNKNOWN with a reason and never a synthesized balance. A funded, low or depleted answer needs a provider, so
// the specs below stand the billing stub up through the same fixture the other billing-configured specs use. Note
// the outcome of a stub that serves no wallet route: the missing endpoint answers 404, which the M360 adapter
// classifies as UNSUPPORTED — a declared capability gap — and not as PROVIDER_UNAVAILABLE, which is reserved for a
// provider that was asked and failed to answer.
var _ = Describe("Spend status", Label("billing", "area:metering"), func() {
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
		Expect(spendStatus.GetState()).To(Equal(publicv1.SpendState_SPEND_STATE_UNKNOWN))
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
		Expect(body).To(HaveKeyWithValue("state", "SPEND_STATE_UNKNOWN"))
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
		Expect(printed).To(HaveKeyWithValue("state", "SPEND_STATE_UNKNOWN"))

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
		Expect(response.GetStatus().GetState()).To(Equal(privatev1.SpendState_SPEND_STATE_UNKNOWN))
		Expect(response.GetStatus().GetBalance()).To(BeNil())
	})
})

// These specs point the deployed grpc-server at a deterministic wallet stub through the real M360 settings, so a
// funded, low and depleted wallet is read end to end: provider wire shape, adapter normalization, server mapping
// and the public route. They restart the shared grpc-server, so they carry the same gate and Serial marker as the
// other billing-configured specs.
var _ = Describe("Spend status with a stub M360", Label("billing", "billing-configured", "area:metering"), Serial, func() {
	var accounts []billingfake.AccountSpec

	BeforeEach(func(ctx context.Context) {
		listen, stubURL := os.Getenv("OSAC_IT_BILLING_STUB_LISTEN"), os.Getenv("OSAC_IT_BILLING_STUB_URL")
		if listen == "" || stubURL == "" {
			Skip("OSAC_IT_BILLING_STUB_LISTEN and OSAC_IT_BILLING_STUB_URL are not set")
		}
		// Discovery retains OSAC rows, so every spec gets fresh provider accounts with unique references.
		suffix := uuid.New()
		accounts = []billingfake.AccountSpec{
			{ID: uuid.New(), Name: "spend-funded-" + suffix, ExternalID: "spend-funded-" + suffix,
				RawStatus: "Active", ApprovalStatus: "Approved",
				Wallet: &billingfake.WalletSpec{Balance: "1250.00", Currency: "USD", State: billing.SpendStateFunded}},
			{ID: uuid.New(), Name: "spend-low-" + suffix, ExternalID: "spend-low-" + suffix,
				RawStatus: "Active", ApprovalStatus: "Approved",
				Wallet: &billingfake.WalletSpec{Balance: "42.50", Currency: "USD", State: billing.SpendStateLow}},
			{ID: uuid.New(), Name: "spend-depleted-" + suffix, ExternalID: "spend-depleted-" + suffix,
				RawStatus: "Active", ApprovalStatus: "Approved",
				Wallet: &billingfake.WalletSpec{Balance: "0", Currency: "USD", State: billing.SpendStateDepleted}},
		}
		stub := billingstub.New(billingfake.Scenario{Accounts: accounts})
		configureBillingStub(ctx, stub, listen, stubURL)
	})

	// discover waits for the deployed controller to record the provider account the assignment has to name.
	discover := func(ctx context.Context, name string) *privatev1.BillingAccount {
		GinkgoHelper()
		client := privatev1.NewBillingAccountsClient(tool.InternalView().AdminConn())
		var account *privatev1.BillingAccount
		Eventually(ctx, func(g Gomega) {
			pollCtx, cancel := context.WithTimeout(ctx, billingPollRequestTimeout)
			defer cancel()
			response, err := client.List(pollCtx, privatev1.BillingAccountsListRequest_builder{
				Filter: new(fmt.Sprintf("this.status.display_name == %q", name)),
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(response.GetItems()).To(HaveLen(1))
			account = response.GetItems()[0]
			g.Expect(account.GetStatus().GetState()).To(Equal(
				privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE))
			g.Expect(account.GetStatus().GetProviderAccountReference()).ToNot(BeEmpty())
		}, time.Minute, time.Second).Should(Succeed())
		return account
	}

	// assign creates a tenant and makes the account its current billing assignment, returning the tenant name.
	assign := func(ctx context.Context, account *privatev1.BillingAccount) string {
		GinkgoHelper()
		tenant := newBillingTenant(ctx, nil, nil)
		name := tenant.GetMetadata().GetName()
		created, err := privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().AdminConn()).Create(ctx,
			privatev1.TenantBillingAssignmentsCreateRequest_builder{
				Object: privatev1.TenantBillingAssignment_builder{
					Metadata: privatev1.Metadata_builder{Name: "spend-" + uuid.New(), Tenant: name}.Build(),
					Spec: privatev1.TenantBillingAssignmentSpec_builder{
						BillingAccount: privatev1.BillingAccountReference_builder{Id: account.GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(created.GetObject().GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		return name
	}

	It("reads a funded, low and depleted wallet through the public route", func(ctx context.Context) {
		states := []struct {
			account     int
			state       publicv1.SpendState
			balance     string
			eligibility publicv1.SpendProvisioningEligibility
		}{
			{0, publicv1.SpendState_SPEND_STATE_FUNDED, "1250.00",
				publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE},
			{1, publicv1.SpendState_SPEND_STATE_LOW, "42.50",
				publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE},
			{2, publicv1.SpendState_SPEND_STATE_DEPLETED, "0",
				publicv1.SpendProvisioningEligibility_SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE},
		}
		client := publicv1.NewSpendStatusesClient(tool.ExternalView().AdminConn())
		for _, want := range states {
			name := accounts[want.account].Name
			account := discover(ctx, name)
			tenant := assign(ctx, account)
			response, err := client.Get(ctx, publicv1.SpendStatusesGetRequest_builder{Tenant: tenant}.Build())
			Expect(err).ToNot(HaveOccurred(), name)
			report := response.GetStatus()
			Expect(report.GetTenant()).To(Equal(tenant), name)
			Expect(report.GetState()).To(Equal(want.state), name)
			Expect(report.GetBalance().GetAmount()).To(Equal(want.balance), name)
			Expect(report.GetBalance().GetCurrency()).To(Equal("USD"), name)
			Expect(report.GetProvisioningEligibility()).To(Equal(want.eligibility), name)
			Expect(report.GetUnknownReason()).To(Equal(
				publicv1.SpendUnknownReason_SPEND_UNKNOWN_REASON_UNSPECIFIED), name)
			// The documented wallet endpoint holds settled money and names no other mode, so the adapter reports
			// the prepaid mode for every wallet it reads.
			Expect(report.GetFundingMode()).To(Equal(
				publicv1.SpendFundingMode_SPEND_FUNDING_MODE_PREPAID_WALLET), name)
			Expect(report.GetRetrievedAt()).ToNot(BeNil(), name)
			// Read-through: the answer is at most one provider round trip old.
			Expect(report.GetStaleness().AsDuration()).To(And(
				BeNumerically(">=", 0), BeNumerically("<", time.Minute)), name)
		}
	})
})
