/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package it

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	crclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/osac-project/osac/fulfillment-service/internal/auth"
	"github.com/osac-project/osac/fulfillment-service/internal/billing"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingstub"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
	publicv1 "github.com/osac-project/osac/proto/gen/osac/public/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

// The dev deployment configures no billing provider, so these specs exercise disabled mode end to end. They need no
// provider, hence no provider call can happen.
var _ = Describe("Billing provider status", Label("billing", "area:metering"), func() {
	It("is shown by the CLI as NOT_CONFIGURED", func(ctx context.Context) {
		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, exitCode := tool.RunCLI(ctx, homeDir, "login", "https://"+internalServiceAddr,
			"--private", "--insecure", "--flow=password", "--user="+adminUsername, "--password="+adminsPassword)
		Expect(exitCode).To(Equal(0), "login: %s", stderr)

		stdout, _, exitCode := tool.RunCLI(ctx, homeDir, "get", "billingproviderstatus", "-o", "json")
		Expect(exitCode).To(Equal(0))
		Expect(stdout).To(MatchJSON(`{
			"@type": "type.googleapis.com/osac.private.v1.BillingProviderStatus",
			"state": "BILLING_PROVIDER_STATE_NOT_CONFIGURED",
			"usage_delivery_state": "BILLING_USAGE_DELIVERY_STATE_UNKNOWN"
		}`))
		items := billingCLIItems(ctx, homeDir, "billingproviderstatus", "yaml", "osac.private.v1.BillingProviderStatus")
		Expect(items).To(ConsistOf(map[string]any{
			"@type":                "type.googleapis.com/osac.private.v1.BillingProviderStatus",
			"state":                "BILLING_PROVIDER_STATE_NOT_CONFIGURED",
			"usage_delivery_state": "BILLING_USAGE_DELIVERY_STATE_UNKNOWN",
		}))
		table := expectBillingCLITable(ctx, homeDir, "billingproviderstatus", []string{
			"STATE", "PROVIDER", "MESSAGE", "CAPABILITIES", "LAST-SUCCESSFUL-CHECK", "USAGE-DELIVERY",
		}, 1)
		Expect(strings.Fields(strings.Split(strings.TrimSpace(table), "\n")[1])).To(Equal(
			[]string{"NOT_CONFIGURED", "-", "-", "-", "-", "UNKNOWN"}))
	})
})

// These specs point the deployed grpc-server at a deterministic stub M360 server through the real M360 settings
// (--billing-provider=m360), mounted at the chart's paths, so they exercise the real adapter. The stub runs in this
// test process and serves TLS with a certificate for the host of its URL, signed by a test CA that the specs mount as
// --billing-ca-file. The cluster must reach the stub, which depends on the environment, so the specs are skipped
// unless both variables are set:
//
//	OSAC_IT_BILLING_STUB_LISTEN  address to bind, such as 0.0.0.0:18443
//	OSAC_IT_BILLING_STUB_URL     URL of that listener as seen from the cluster, such as https://172.18.0.1:18443
//
// They restart the shared grpc-server, so they must not overlap other specs.
var _ = Describe("Billing provider status with a stub M360", Label("billing", "billing-configured", "area:metering"), Serial, func() {
	var (
		stub           *billingstub.Stub
		stubURL        string
		accounts       []billingfake.AccountSpec
		correlationIDs []string
	)

	// The scenario lists the substring-only candidate before the exact match, so a resolver that keeps the first
	// provider match fails instead of passing by accident.
	accountScenario := func() billingfake.Scenario {
		return billingfake.Scenario{Accounts: []billingfake.AccountSpec{accounts[1], accounts[0]}}
	}

	// expectCleanLog checks the grpc-server log of every current pod: the provider was configured, and neither the
	// credential, the base URL nor the credential path leaked into it.
	expectCleanLog := func(ctx context.Context) {
		GinkgoHelper()
		current := &appsv1.Deployment{}
		Expect(tool.KubeClient().Get(ctx, crclient.ObjectKey{Namespace: billingStubNamespace,
			Name: billingStubDeployment}, current)).To(Succeed())
		pods := &corev1.PodList{}
		Expect(tool.KubeClient().List(ctx, pods, crclient.InNamespace(billingStubNamespace),
			crclient.MatchingLabels(current.Spec.Selector.MatchLabels))).To(Succeed())
		checked := 0
		for _, pod := range pods.Items {
			// A pod of the previous revision can still be terminating after the rollout.
			if pod.DeletionTimestamp != nil {
				continue
			}
			raw, err := tool.KubeClientSet().CoreV1().Pods(billingStubNamespace).GetLogs(pod.Name,
				&corev1.PodLogOptions{Container: billingStubContainer}).DoRaw(ctx)
			Expect(err).ToNot(HaveOccurred())
			var entries []map[string]any
			for _, line := range strings.Split(string(raw), "\n") {
				var entry map[string]any
				if json.Unmarshal([]byte(line), &entry) == nil {
					entries = append(entries, entry)
				}
			}
			Expect(entries).To(ContainElement(SatisfyAll(HaveKeyWithValue("msg", "Billing provider configured"),
				HaveKeyWithValue("provider", "m360"))), "pod %s", pod.Name)
			absentValues := []string{"configured but unusable", "failed to build", billingStubToken, stubURL,
				billingStubCredentialFile}
			for _, account := range accounts {
				absentValues = append(absentValues, account.ID)
				if account.ExternalID != "" {
					absentValues = append(absentValues, account.ExternalID)
				}
			}
			absentValues = append(absentValues, correlationIDs...)
			for _, absent := range absentValues {
				Expect(string(raw)).ToNot(ContainSubstring(absent), "pod %s", pod.Name)
			}
			checked++
		}
		Expect(checked).To(BeNumerically(">", 0))
	}

	BeforeEach(func(ctx context.Context) {
		listen := os.Getenv("OSAC_IT_BILLING_STUB_LISTEN")
		stubURL = os.Getenv("OSAC_IT_BILLING_STUB_URL")
		if listen == "" || stubURL == "" {
			Skip("OSAC_IT_BILLING_STUB_LISTEN and OSAC_IT_BILLING_STUB_URL are not set")
		}
		// Discovery retains OSAC account/history rows. Never reuse a provider reference, display name, or tenant
		// between specs or reruns, including when the same database is reused.
		suffix := uuid.New()
		correlationIDs = nil
		accounts = []billingfake.AccountSpec{
			{ID: uuid.New(), Name: "billing-stub-first-" + suffix, ExternalID: "billing-correlation-" + suffix,
				RawStatus: "Active", ApprovalStatus: "Approved"},
			// M360's substring search returns both accounts for the first value. Only one is an exact match.
			{ID: uuid.New(), Name: "billing-stub-second-" + suffix, ExternalID: "billing-correlation-" + suffix + "-other",
				RawStatus: "Active", ApprovalStatus: "Approved"},
		}
		stub = billingstub.New(accountScenario())
		configureBillingStub(ctx, stub, listen, stubURL)
	})

	// Each List reaches the deployed private service; no database fixture inserts or fake adapter are involved.
	findAccount := func(ctx context.Context, name string) *privatev1.BillingAccount {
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
		}, time.Minute, time.Second).Should(Succeed())
		Expect(account.GetStatus().GetProviderKey()).To(Equal("m360"))
		Expect(account.GetStatus().GetState()).To(Equal(privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE))
		Expect(account.GetStatus().GetStateObservationTimestamp()).ToNot(BeNil())
		if account.GetStatus().GetExternalBillingAccountId() != "" {
			correlationIDs = append(correlationIDs, account.GetStatus().GetExternalBillingAccountId())
		}
		return account
	}

	newTenant := func(ctx context.Context) string {
		GinkgoHelper()
		// Tenant references are tenant names, not object UUIDs.
		return newBillingTenant(ctx, nil, nil).GetMetadata().GetName()
	}

	// Prove assignment-time resolution reads the selected account and, when a value is
	// established, scans for the exact correlation value. M360 has no correlation-write
	// operation: discovery, assignment, and remediation must all remain read-only.
	expectReadOnlyResolution := func(nativeID, value string, since int) {
		GinkgoHelper()
		requests := stub.Requests()[since:]
		path := "/api/v1/external/accounts/" + nativeID
		readAccount, scanned := false, false
		for _, request := range requests {
			if request.Failed {
				continue
			}
			if request.Method == "GET" && request.Op == "GetAccount" && request.Path == path {
				readAccount = true
			}
			if readAccount && request.Method == "GET" && request.Op == "ListAccounts" &&
				request.Path == "/api/v1/external/accounts" {
				query, err := url.ParseQuery(request.Query)
				Expect(err).ToNot(HaveOccurred())
				if query.Get("q") == value {
					scanned = true
				}
			}
		}
		Expect(readAccount).To(BeTrue(), "resolution must read the selected account through the real adapter")
		if value == "" {
			// An empty value must not enumerate every provider account.
			Expect(scanned).To(BeFalse(), "an absent value must not scan provider accounts")
		} else {
			Expect(scanned).To(BeTrue(), "resolution must scan provider accounts for the exact correlation value")
		}
		Expect(stub.Writes()).To(BeEmpty(), "OSAC must never attempt an M360 account PUT or any other provider write")
	}

	It("reads platform accounts and singleton status through the private CLI", func(ctx context.Context) {
		first, second := findAccount(ctx, accounts[0].Name), findAccount(ctx, accounts[1].Name)
		tenant := newTenant(ctx)
		home := newBillingCLI(ctx, tenant, true)
		pkg := "osac.private.v1."
		for _, format := range []string{"json", "yaml"} {
			// Keys are immutable OSAC id/name, not a display label, native id or attribution token.
			for _, key := range []string{first.GetId(), first.GetMetadata().GetName()} {
				items := billingCLIItems(ctx, home, "billingaccount", format, pkg+"BillingAccount", key,
					"--filter", `this.status.state == 1 && has(this.status.state_observation_timestamp) && this.status.state_observation_timestamp <= now`)
				Expect(items).To(HaveLen(1))
				Expect(items[0]).To(HaveKeyWithValue("id", first.GetId()))
				Expect(items[0]).To(HaveKey("spec"))
				metadata := items[0]["metadata"].(map[string]any)
				Expect(metadata).To(HaveKeyWithValue("name", first.GetMetadata().GetName()))
				Expect(metadata).To(HaveKeyWithValue("tenant", "system"))
				Expect(metadata).ToNot(HaveKey("project"))
				observed := items[0]["status"].(map[string]any)
				Expect(observed).To(HaveKeyWithValue("display_name", accounts[0].Name))
				Expect(observed).To(HaveKeyWithValue("provider_external_id", accounts[0].ExternalID))
				Expect(observed).To(HaveKeyWithValue("external_billing_account_id", accounts[0].ExternalID),
					"discovery adopts the provider external ID into an empty attribution token")
				Expect(observed).To(HaveKeyWithValue("state", "BILLING_ACCOUNT_STATE_ACTIVE"))
				Expect(observed).To(HaveKeyWithValue("provider_account_reference", accounts[0].ID))
			}
			many := billingCLIItems(ctx, home, "billingaccounts", format, pkg+"BillingAccount",
				first.GetId(), second.GetMetadata().GetName())
			Expect(many).To(HaveLen(2))
			Expect([]any{many[0]["id"], many[1]["id"]}).To(ConsistOf(first.GetId(), second.GetId()))
			for _, key := range []string{accounts[0].Name, accounts[0].ID, accounts[0].ExternalID} {
				Expect(billingCLIItems(ctx, home, "billingaccount", format, pkg+"BillingAccount", key)).To(BeEmpty())
			}
			Expect(billingCLIItems(ctx, home, "billingaccount", format, pkg+"BillingAccount", first.GetId(),
				"--filter", fmt.Sprintf("this.metadata.tenant == %q", tenant))).To(BeEmpty(),
				"explicit caller scope must remain, even for a platform account")
			provider := billingCLIItems(ctx, home, "billingproviderstatus", format, pkg+"BillingProviderStatus")
			Expect(provider).To(HaveLen(1))
			Expect(provider[0]).To(HaveKeyWithValue("state", "BILLING_PROVIDER_STATE_AVAILABLE"))
			Expect(provider[0]).To(HaveKeyWithValue("provider_key", "m360"))
			Expect(provider[0]).To(HaveKeyWithValue("usage_delivery_state", "BILLING_USAGE_DELIVERY_STATE_UNKNOWN"))
		}
		headers := []string{
			"ID", "DELETING", "NAME", "PROVIDER", "DISPLAY-NAME", "CURRENCY", "STATE",
			"EXTERNAL-BILLING-ACCOUNT-ID", "STATUS-OBSERVED",
		}
		table := expectBillingCLITable(ctx, home, "billingaccount", headers, 2, first.GetId(), second.GetMetadata().GetName())
		Expect(table).To(ContainSubstring(accounts[0].Name))
		Expect(table).To(ContainSubstring(first.GetMetadata().GetName()))
		Expect(table).ToNot(ContainSubstring(accounts[0].ID), "private native identity is not a default column")
		expectBillingCLITable(ctx, home, "billingaccount", headers, 1, first.GetMetadata().GetName())
		expectBillingCLITable(ctx, home, "billingaccount", headers, 0, accounts[0].Name)
		expectBillingCLITable(ctx, home, "billingproviderstatus", []string{
			"STATE", "PROVIDER", "MESSAGE", "CAPABILITIES", "LAST-SUCCESSFUL-CHECK", "USAGE-DELIVERY",
		}, 1)
		Expect(stub.Writes()).To(BeEmpty())
	})

	It("retains 1001 stored accounts across two legal provider discovery epochs and pages them through the private API", func(ctx context.Context) {
		prefix := "billing-inventory-" + uuid.New() + "-"
		inventory := make([]billingfake.AccountSpec, 1001)
		for i := range inventory {
			inventory[i] = billingfake.AccountSpec{ID: uuid.New(), Name: fmt.Sprintf("%s%04d", prefix, i),
				ExternalID: fmt.Sprintf("inventory-attribution-%s%04d", prefix, i), RawStatus: "Active", ApprovalStatus: "Approved"}
		}
		// A single 1001-account provider walk is deliberately MALFORMED (20 x 50 maximum).
		// This positive case accumulates retained rows across two separately bounded walks instead.
		stub.SetScenario(billingfake.Scenario{Accounts: inventory[:1000]})
		client := privatev1.NewBillingAccountsClient(tool.InternalView().AdminConn())
		filter := fmt.Sprintf("this.status.display_name.startsWith(%q)", prefix)
		eventuallyStored := func(total int32) {
			GinkgoHelper()
			Eventually(ctx, func(g Gomega) {
				pollCtx, cancel := context.WithTimeout(ctx, billingPollRequestTimeout)
				defer cancel()
				response, err := client.List(pollCtx, privatev1.BillingAccountsListRequest_builder{
					Filter: &filter, Limit: new(int32(37)),
				}.Build())
				g.Expect(err).ToNot(HaveOccurred())
				g.Expect(response.GetTotal()).To(Equal(total))
				g.Expect(response.GetSize()).To(Equal(int32(37)))
				g.Expect(response.GetItems()).To(HaveLen(37))
			}, time.Minute, time.Second).Should(Succeed())
		}
		eventuallyStored(1000)
		before := stub.Succeeded("ListAccounts")
		Expect(before).To(Equal(50), "the first legal discovery uses 50 ordinary 20-account pages")
		stub.SetScenario(billingfake.Scenario{Accounts: inventory[1000:]})
		// Poll List through the normal 30-second freshness window; no sleep, restart or cache override.
		eventuallyStored(1001)
		Expect(stub.Succeeded("ListAccounts")).To(BeNumerically(">", before))
		pagedNames := map[string]bool{}
		for offset := int32(0); offset < 1001; offset += 37 {
			page, err := client.List(ctx, privatev1.BillingAccountsListRequest_builder{
				Filter: &filter, Offset: new(offset), Limit: new(int32(37)),
			}.Build())
			Expect(err).ToNot(HaveOccurred())
			for _, account := range page.GetItems() {
				name := account.GetStatus().GetDisplayName()
				Expect(pagedNames).ToNot(HaveKey(name))
				pagedNames[name] = true
			}
		}
		Expect(pagedNames).To(HaveLen(1001))
		for _, account := range inventory {
			Expect(pagedNames).To(HaveKey(account.Name))
		}
		tenant := newTenant(ctx)
		home := newBillingCLI(ctx, tenant, true)
		latest := billingCLIItems(ctx, home, "billingaccounts", "json", "osac.private.v1.BillingAccount",
			"--filter", fmt.Sprintf("this.status.display_name == %q", inventory[1000].Name))
		Expect(latest).To(HaveLen(1))
		Expect(latest[0]["status"]).To(HaveKeyWithValue("state", "BILLING_ACCOUNT_STATE_ACTIVE"))
		// The generic CLI sends no page limit, so the server's default first page of 100 applies. CLI paging is
		// tracked by OSAC-8148; the private API loop above proves that all 1001 stored accounts are retrievable.
		for _, format := range []string{"json", "yaml"} {
			items := billingCLIItems(ctx, home, "billingaccounts", format, "osac.private.v1.BillingAccount", "--filter", filter)
			Expect(items).To(HaveLen(100))
			ids, names := map[string]bool{}, map[string]bool{}
			for _, item := range items {
				id := item["id"].(string)
				Expect(id).ToNot(BeEmpty())
				Expect(ids).ToNot(HaveKey(id))
				ids[id] = true
				observed := item["status"].(map[string]any)
				name := observed["display_name"].(string)
				Expect(names).ToNot(HaveKey(name))
				names[name] = true
				Expect(observed["state"]).To(BeElementOf("BILLING_ACCOUNT_STATE_ACTIVE", "BILLING_ACCOUNT_STATE_UNKNOWN"))
			}
		}
		expectBillingCLITable(ctx, home, "billingaccounts", []string{
			"ID", "DELETING", "NAME", "PROVIDER", "DISPLAY-NAME", "CURRENCY", "STATE",
			"EXTERNAL-BILLING-ACCOUNT-ID", "STATUS-OBSERVED",
		}, 100, "--filter", filter)
		end, err := client.List(ctx, privatev1.BillingAccountsListRequest_builder{
			Filter: &filter, Offset: new(int32(1001)), Limit: new(int32(37)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(end.GetTotal()).To(Equal(int32(1001)))
		Expect(end.GetSize()).To(BeZero())
		Expect(end.GetItems()).To(BeEmpty())
		Expect(stub.Writes()).To(BeEmpty())
	})

	It("rejects an oversized single provider walk without printing partial CLI inventory", func(ctx context.Context) {
		inventory := make([]billingfake.AccountSpec, 1001)
		prefix := "billing-oversized-" + uuid.New() + "-"
		for i := range inventory {
			inventory[i] = billingfake.AccountSpec{ID: uuid.New(), Name: fmt.Sprintf("%s%04d", prefix, i),
				RawStatus: "Active", ApprovalStatus: "Approved"}
		}
		stub.SetScenario(billingfake.Scenario{Accounts: inventory})
		response, err := privatev1.NewBillingAccountsClient(tool.InternalView().AdminConn()).List(ctx,
			privatev1.BillingAccountsListRequest_builder{}.Build())
		Expect(response).To(BeNil())
		expectBillingReason(err, "MALFORMED")
		Expect(stub.Succeeded("ListAccounts")).To(Equal(50))
		home := newBillingCLI(ctx, newTenant(ctx), true)
		for _, format := range []string{"table", "json", "yaml"} {
			// The failed API call above opens the deployment's discovery-failure backoff. Poll until a fresh walk is
			// admitted and prove the stub served that walk for this format instead of passing on UNAVAILABLE.
			Eventually(ctx, func(g Gomega) {
				before := stub.Succeeded("ListAccounts")
				pollCtx, cancel := context.WithTimeout(ctx, billingPollRequestTimeout)
				defer cancel()
				stdout, stderr, code := tool.RunCLI(pollCtx, home, "get", "billingaccounts", "-o", format)
				g.Expect(code).ToNot(Equal(0), "stderr: %s", stderr)
				g.Expect(stdout).To(BeEmpty(), "failed discovery must not emit partial inventory in %s", format)
				g.Expect(stderr).To(ContainSubstring("MALFORMED"), "stderr: %s", stderr)
				g.Expect(stub.Succeeded("ListAccounts")).To(Equal(before+50),
					"the %s request must serve a fresh oversized provider walk", format)
			}, time.Minute, time.Second).Should(Succeed())
		}
		Expect(stub.Writes()).To(BeEmpty())
	})

	It("observes provider IDs during discovery and establishes attribution on Create and reassignment Update using exact-match reads only", func(ctx context.Context) {
		first := findAccount(ctx, accounts[0].Name)
		second := findAccount(ctx, accounts[1].Name)
		Expect(first.GetId()).ToNot(BeEmpty())
		Expect(second.GetId()).ToNot(BeEmpty())
		Expect(first.GetId()).ToNot(BeElementOf(accounts[0].ID, accounts[1].ID))
		Expect(second.GetId()).ToNot(BeElementOf(accounts[0].ID, accounts[1].ID, first.GetId()))
		Expect(first.GetStatus().GetProviderExternalId()).To(Equal(accounts[0].ExternalID))
		Expect(second.GetStatus().GetProviderExternalId()).To(Equal(accounts[1].ExternalID))
		Expect(first.GetStatus().GetExternalBillingAccountId()).To(Equal(accounts[0].ExternalID))
		Expect(second.GetStatus().GetExternalBillingAccountId()).To(Equal(accounts[1].ExternalID))
		Expect(stub.Succeeded("ListAccounts")).To(BeNumerically(">", 0))
		Expect(stub.Succeeded("GetAccount")).To(BeZero(), "discovery must not resolve attribution")
		Expect(stub.Writes()).To(BeEmpty(), "discovery must not perform account writes")
		tenant := newTenant(ctx)
		home := newBillingCLI(ctx, tenant, true)
		client := privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().AdminConn())
		beforeCreate := len(stub.Requests())
		created, err := client.Create(ctx, privatev1.TenantBillingAssignmentsCreateRequest_builder{
			Object: privatev1.TenantBillingAssignment_builder{
				Metadata: privatev1.Metadata_builder{Name: "billing-" + uuid.New(), Tenant: tenant}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: first.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		assignment := created.GetObject()
		Expect(assignment.GetId()).ToNot(BeEmpty())
		Expect(assignment.GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(assignment.GetSpec().GetBillingAccount().GetId()).To(Equal(first.GetId()))
		Expect(assignment.GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		Expect(assignment.GetStatus().GetMessage()).To(BeEmpty())
		Expect(assignment.GetStatus().GetEffectiveFromTimestamp()).ToNot(BeNil())
		Expect(assignment.GetStatus().GetEffectiveToTimestamp()).To(BeNil())
		Expect(assignment.GetMetadata().GetCreator()).ToNot(BeEmpty())
		expectBillingAssignmentCLI(ctx, home, []*privatev1.TenantBillingAssignment{assignment}, assignment.GetId())
		expectReadOnlyResolution(accounts[0].ID, accounts[0].ExternalID, beforeCreate)
		refreshed := findAccount(ctx, accounts[0].Name)
		Expect(refreshed.GetId()).To(Equal(first.GetId()))
		firstToken := refreshed.GetStatus().GetExternalBillingAccountId()
		Expect(firstToken).To(Equal(accounts[0].ExternalID))
		Expect(firstToken).ToNot(BeElementOf(tenant, accounts[0].ID, first.GetId()))
		Expect(findAccount(ctx, accounts[1].Name).GetStatus().GetExternalBillingAccountId()).To(Equal(accounts[1].ExternalID),
			"the substring match must not move attribution to the unselected account")

		beforeUpdate := len(stub.Requests())
		updated, err := client.Update(ctx, privatev1.TenantBillingAssignmentsUpdateRequest_builder{
			Object: privatev1.TenantBillingAssignment_builder{
				Id: assignment.GetId(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: second.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetId()).ToNot(Equal(assignment.GetId()))
		Expect(updated.GetObject().GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(updated.GetObject().GetSpec().GetBillingAccount().GetId()).To(Equal(second.GetId()))
		Expect(updated.GetObject().GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		Expect(updated.GetObject().GetStatus().GetMessage()).To(BeEmpty())
		Expect(updated.GetObject().GetStatus().GetEffectiveFromTimestamp()).ToNot(BeNil())
		Expect(updated.GetObject().GetStatus().GetEffectiveToTimestamp()).To(BeNil())
		expectReadOnlyResolution(accounts[1].ID, accounts[1].ExternalID, beforeUpdate)
		refreshed = findAccount(ctx, accounts[1].Name)
		Expect(refreshed.GetId()).To(Equal(second.GetId()))
		secondToken := refreshed.GetStatus().GetExternalBillingAccountId()
		Expect(secondToken).To(Equal(accounts[1].ExternalID))
		Expect(secondToken).ToNot(BeElementOf(tenant, accounts[1].ID, second.GetId(), firstToken))
		Expect(findAccount(ctx, accounts[0].Name).GetStatus().GetExternalBillingAccountId()).To(Equal(firstToken),
			"reassignment must not change the original account's attribution")
		old, err := client.Get(ctx, privatev1.TenantBillingAssignmentsGetRequest_builder{Id: assignment.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(old.GetObject().GetSpec().GetBillingAccount().GetId()).To(Equal(first.GetId()))
		Expect(proto.Equal(old.GetObject().GetStatus().GetEffectiveFromTimestamp(),
			assignment.GetStatus().GetEffectiveFromTimestamp())).To(BeTrue())
		Expect(old.GetObject().GetStatus().GetEffectiveToTimestamp()).ToNot(BeNil())
		Expect(proto.Equal(old.GetObject().GetStatus().GetEffectiveToTimestamp(),
			updated.GetObject().GetStatus().GetEffectiveFromTimestamp())).To(BeTrue())
		history, err := client.List(ctx, privatev1.TenantBillingAssignmentsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q", tenant)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(history.GetItems()).To(HaveLen(2), "reassignment must retain both contiguous intervals")
		active := 0
		for _, interval := range history.GetItems() {
			if interval.GetStatus().GetEffectiveToTimestamp() == nil {
				active++
				Expect(interval.GetId()).To(Equal(updated.GetObject().GetId()))
			}
		}
		Expect(active).To(Equal(1), "exactly one interval must remain active after reassignment")
		Expect(history.GetSize()).To(Equal(int32(2)))
		Expect(history.GetTotal()).To(Equal(int32(2)))
		expectBillingAssignmentCLI(ctx, home, history.GetItems())
		expectBillingAssignmentCLI(ctx, home, []*privatev1.TenantBillingAssignment{old.GetObject()},
			assignment.GetMetadata().GetName(), "--filter", "has(this.status.effective_to_timestamp)")
		expectBillingAssignmentCLI(ctx, home, []*privatev1.TenantBillingAssignment{updated.GetObject()},
			"--filter", `this.status.connection_state == 2 && !has(this.status.effective_to_timestamp) && this.status.effective_from_timestamp <= now`)
		privateHome := newBillingCLI(ctx, tenant, true)
		expectBillingAssignmentCLI(ctx, privateHome, history.GetItems(), assignment.GetId(), updated.GetObject().GetMetadata().GetName())
		expectBillingAssignmentCLI(ctx, privateHome, []*privatev1.TenantBillingAssignment{updated.GetObject()}, updated.GetObject().GetId())
		expectBillingAssignmentCLI(ctx, privateHome, nil, assignment.GetId(), "--filter", "!has(this.status.effective_to_timestamp)")
		otherHome := newBillingCLI(ctx, newTenant(ctx), true)
		expectBillingAssignmentCLI(ctx, otherHome, nil, assignment.GetId(), "--filter",
			fmt.Sprintf("this.metadata.tenant == %q || this.id == %q", tenant, assignment.GetId()))
		// The admin is universal; the preceding empty result is a saved-selection intersection, not auth proof.
		// A real non-admin token must be denied by the billing method allow-list, not leak foreign history.
		_, err = privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().UserConn()).Get(ctx,
			privatev1.TenantBillingAssignmentsGetRequest_builder{Id: assignment.GetId()}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		_, err = privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().UserConn()).List(ctx,
			privatev1.TenantBillingAssignmentsListRequest_builder{Filter: new(fmt.Sprintf("this.metadata.tenant == %q", tenant))}.Build())
		Expect(status.Code(err)).To(Equal(codes.PermissionDenied))
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})

	It("persists PENDING without a provider write and connects after external-admin remediation and Update", func(ctx context.Context) {
		accounts[0].ExternalID = ""
		stub.SetScenario(accountScenario())
		account := findAccount(ctx, accounts[0].Name)
		Expect(account.GetStatus().GetExternalBillingAccountId()).To(BeEmpty())
		tenant := newTenant(ctx)
		home := newBillingCLI(ctx, tenant, true)
		client := privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().AdminConn())
		beforeCreate := len(stub.Requests())
		created, err := client.Create(ctx, privatev1.TenantBillingAssignmentsCreateRequest_builder{
			Object: privatev1.TenantBillingAssignment_builder{
				Metadata: privatev1.Metadata_builder{Name: "billing-" + uuid.New(), Tenant: tenant, Labels: map[string]string{"billing-cli": "configured"}}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: account.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		pending := created.GetObject()
		Expect(pending.GetId()).ToNot(BeEmpty())
		Expect(pending.GetMetadata().GetTenant()).To(Equal(tenant))
		Expect(pending.GetSpec().GetBillingAccount().GetId()).To(Equal(account.GetId()))
		Expect(pending.GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_PENDING))
		remediation := billing.ReasonProviderCorrelationWriteUnsupported +
			": set externalId on the account in the provider"
		Expect(pending.GetStatus().GetMessage()).To(Equal(remediation))
		Expect(pending.GetStatus().GetEffectiveFromTimestamp()).ToNot(BeNil())
		Expect(pending.GetStatus().GetEffectiveToTimestamp()).To(BeNil())
		Expect(pending.GetMetadata().GetCreator()).ToNot(BeEmpty())
		expectBillingAssignmentCLI(ctx, home, []*privatev1.TenantBillingAssignment{pending}, pending.GetMetadata().GetName(),
			"--filter", `this.metadata.labels["billing-cli"] == "configured" && this.status.connection_state == 1 && !has(this.status.effective_to_timestamp)`)
		Expect(stub.Writes()).To(BeEmpty(), "unsupported capability must not attempt even a failed PUT")
		// Neither side has a value, so resolution reads the selected account without scanning.
		expectReadOnlyResolution(accounts[0].ID, "", beforeCreate)
		accountID := account.GetId()
		account = findAccount(ctx, accounts[0].Name)
		Expect(account.GetId()).To(Equal(accountID))
		Expect(account.GetStatus().HasExternalBillingAccountId()).To(BeFalse(),
			"PENDING must not invent an OSAC-side correlation")
		persisted, err := client.Get(ctx, privatev1.TenantBillingAssignmentsGetRequest_builder{Id: pending.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(persisted.GetObject().GetStatus().GetConnectionState()).To(Equal(pending.GetStatus().GetConnectionState()))
		Expect(persisted.GetObject().GetStatus().GetMessage()).To(Equal(remediation))
		Expect(persisted.GetObject().GetSpec().GetBillingAccount().GetId()).To(Equal(accountID))

		// A retry without provider-side remediation stays PENDING and must not rotate the OSAC correlation or interval.
		beforeRetry := len(stub.Requests())
		retried, err := client.Update(ctx, privatev1.TenantBillingAssignmentsUpdateRequest_builder{Object: pending}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(retried.GetObject().GetId()).To(Equal(pending.GetId()))
		Expect(retried.GetObject().GetStatus().GetConnectionState()).To(Equal(pending.GetStatus().GetConnectionState()))
		Expect(retried.GetObject().GetStatus().GetMessage()).To(Equal(remediation))
		Expect(proto.Equal(retried.GetObject().GetStatus().GetEffectiveFromTimestamp(),
			pending.GetStatus().GetEffectiveFromTimestamp())).To(BeTrue())
		Expect(retried.GetObject().GetStatus().GetEffectiveToTimestamp()).To(BeNil())
		expectReadOnlyResolution(accounts[0].ID, "", beforeRetry)
		Expect(findAccount(ctx, accounts[0].Name).GetStatus().HasExternalBillingAccountId()).To(BeFalse())

		// Simulate the external provider admin, not an OSAC API write. Preserve every native ID, name and state;
		// only this account's provider-side correlation changes. SetScenario keeps the HTTP request log intact.
		remediated := "billing-correlation-remediated-" + uuid.New()
		accounts[0].ExternalID = remediated
		stub.SetScenario(accountScenario())
		persisted, err = client.Get(ctx, privatev1.TenantBillingAssignmentsGetRequest_builder{Id: pending.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(persisted.GetObject().GetStatus().GetConnectionState()).To(Equal(pending.GetStatus().GetConnectionState()),
			"provider remediation alone must not replace assignment-time revalidation")
		beforeUpdate := len(stub.Requests())
		updated, err := client.Update(ctx, privatev1.TenantBillingAssignmentsUpdateRequest_builder{Object: pending}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(updated.GetObject().GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		Expect(updated.GetObject().GetStatus().GetMessage()).To(BeEmpty())
		Expect(updated.GetObject().GetId()).To(Equal(pending.GetId()))
		Expect(updated.GetObject().GetMetadata().GetCreator()).To(Equal(pending.GetMetadata().GetCreator()))
		Expect(updated.GetObject().GetSpec().GetBillingAccount().GetId()).To(Equal(accountID))
		Expect(proto.Equal(updated.GetObject().GetStatus().GetEffectiveFromTimestamp(),
			pending.GetStatus().GetEffectiveFromTimestamp())).To(BeTrue())
		Expect(updated.GetObject().GetStatus().GetEffectiveToTimestamp()).To(BeNil())
		expectReadOnlyResolution(accounts[0].ID, remediated, beforeUpdate)
		Expect(findAccount(ctx, accounts[0].Name).GetStatus().GetExternalBillingAccountId()).To(Equal(remediated))
		persisted, err = client.Get(ctx, privatev1.TenantBillingAssignmentsGetRequest_builder{Id: pending.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(persisted.GetObject().GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))
		Expect(persisted.GetObject().GetStatus().GetMessage()).To(BeEmpty())
		history, err := client.List(ctx, privatev1.TenantBillingAssignmentsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q", tenant)),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(history.GetItems()).To(HaveLen(1), "same-account revalidation must not create another interval")
		Expect(history.GetItems()[0].GetId()).To(Equal(pending.GetId()))
		Expect(history.GetTotal()).To(Equal(int32(1)))
		Expect(history.GetSize()).To(Equal(int32(1)))
		expectBillingAssignmentCLI(ctx, home, history.GetItems(), pending.GetId(),
			"--filter", `this.status.connection_state == 2 && !has(this.status.effective_to_timestamp)`)
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})

	It("reads retained closed history through the CLI after the billed tenant is physically removed", func(ctx context.Context) {
		account := findAccount(ctx, accounts[0].Name)
		tenant := newBillingTenant(ctx, nil, nil)
		home := newBillingCLI(ctx, tenant.GetMetadata().GetName(), true)
		tenants := privatev1.NewTenantsClient(tool.InternalView().AdminConn())
		waitForTenantSyncedWithFinalizers(ctx, tenants, tenant.GetId())
		assignments := privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().AdminConn())
		created, err := assignments.Create(ctx, privatev1.TenantBillingAssignmentsCreateRequest_builder{
			Object: privatev1.TenantBillingAssignment_builder{
				Metadata: privatev1.Metadata_builder{Name: "billing-retained-" + uuid.New(), Tenant: tenant.GetMetadata().GetName()}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: account.GetId()}.Build(),
				}.Build(),
			}.Build(),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		// The established lifecycle helper also removes named projects: the tenant
		// controller deliberately waits for those, including our saved CLI selection.
		deleteTenant(ctx, tenants, privatev1.NewProjectsClient(tool.InternalView().AdminConn()),
			tenant.GetId(), tenant.GetMetadata().GetName())
		_, err = tenants.Get(ctx, privatev1.TenantsGetRequest_builder{Id: tenant.GetId()}.Build())
		Expect(status.Code(err)).To(Equal(codes.NotFound))
		retained, err := assignments.Get(ctx, privatev1.TenantBillingAssignmentsGetRequest_builder{Id: created.GetObject().GetId()}.Build())
		Expect(err).ToNot(HaveOccurred(), "history must not re-resolve a live tenant")
		Expect(retained.GetObject().GetStatus().GetEffectiveToTimestamp()).ToNot(BeNil())
		Expect(retained.GetObject().GetMetadata().GetCreator()).To(Equal(created.GetObject().GetMetadata().GetCreator()))
		Expect(proto.Equal(retained.GetObject().GetStatus().GetEffectiveFromTimestamp(),
			created.GetObject().GetStatus().GetEffectiveFromTimestamp())).To(BeTrue())
		listed, err := assignments.List(ctx, privatev1.TenantBillingAssignmentsListRequest_builder{
			Filter: new(fmt.Sprintf("this.metadata.tenant == %q", tenant.GetMetadata().GetName())),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(listed.GetSize()).To(Equal(int32(1)))
		Expect(listed.GetTotal()).To(Equal(int32(1)))
		Expect(listed.GetItems()).To(HaveLen(1))
		Expect(proto.Equal(listed.GetItems()[0], retained.GetObject())).To(BeTrue())
		expectBillingAssignmentCLI(ctx, home, listed.GetItems(), retained.GetObject().GetMetadata().GetName(),
			"--filter", "has(this.status.effective_to_timestamp)")
		expectBillingAssignmentCLI(ctx, home, nil, "--filter", "!has(this.status.effective_to_timestamp)")
		Expect(stub.Writes()).To(BeEmpty())
	})

	It("is AVAILABLE when the stub provider answers, using reads only", func(ctx context.Context) {
		Eventually(ctx, func(g Gomega) {
			object, err := billingStubStatus(ctx)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(object.GetState()).To(Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_AVAILABLE))
		}, time.Minute, time.Second).Should(Succeed())
		Expect(stub.Succeeded("HealthCheck")).To(BeNumerically(">", 0))
		// The pod sends the mounted credential to the configured API path.
		Expect(stub.Requests()).To(ContainElement(SatisfyAll(HaveField("Op", "HealthCheck"),
			HaveField("Path", HavePrefix("/api/v1/external/")), HaveField("Authorization", "Bearer "+billingStubToken))))
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})

	It("lists provider rate-card items through the deployed M360 adapter", func(ctx context.Context) {
		By("seeding a catalog item locked to a known instance type before the first rate-card read")
		instanceTypeID := createComputeInstanceTypeFixture(ctx)
		instanceType, err := privatev1.NewInstanceTypesClient(tool.InternalView().AdminConn()).Get(ctx,
			privatev1.InstanceTypesGetRequest_builder{Id: instanceTypeID}.Build())
		Expect(err).ToNot(HaveOccurred())
		instanceTypeName := instanceType.GetObject().GetMetadata().GetName()
		Expect(instanceTypeName).ToNot(BeEmpty())
		template := createComputeInstanceTemplateFixture(ctx, nil, nil)
		item := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(),
			publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: "shared"}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: template}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
						Locked: publicv1.InstanceTypeReference_builder{Name: instanceTypeName, Shared: true}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		stub.SetScenario(billingRateCardScenario(instanceTypeName))

		By("reading the private API through the real provider configuration, TLS and normalization path")
		client := privatev1.NewProviderRateCardItemsClient(tool.InternalView().AdminConn())
		var response *privatev1.ProviderRateCardItemsListResponse
		Eventually(ctx, func(g Gomega) {
			var err error
			response, err = client.List(ctx, privatev1.ProviderRateCardItemsListRequest_builder{
				Service: new("compute_instance"), CurrencyCode: new("USD"),
			}.Build())
			g.Expect(err).ToNot(HaveOccurred())
		}, time.Minute, time.Second).Should(Succeed())
		Expect(response.GetTotal()).To(Equal(int32(1)))
		Expect(response.GetItems()).To(HaveLen(1))
		row := response.GetItems()[0]
		Expect(row.GetService()).To(Equal("compute_instance"))
		Expect(row.GetCurrencyCode()).To(Equal("USD"))
		Expect(row.GetRate().GetAmount()).To(Equal("0.00125"))
		Expect(row.GetRate().GetUnit()).To(Equal("second"))
		Expect(row.GetResourceConditions()).To(HaveLen(1))
		condition := row.GetResourceConditions()[0]
		Expect(condition.GetDimension()).To(Equal("instance_type"))
		Expect(condition.GetOperator()).To(Equal(privatev1.BillingRateMatchOperator_BILLING_RATE_MATCH_OPERATOR_EQUALS))
		Expect(condition.GetValue()).To(Equal(instanceTypeName))
		Expect(row.GetCatalogItemMatches()).To(ContainElement(item.GetMetadata().GetName()))

		By("proving the pod made only the three expected provider GETs, never writes")
		Expect(stub.Requests()).To(ConsistOf(
			SatisfyAll(HaveField("Op", "FindServiceByName"),
				HaveField("Path", "/api/v1/external/services")),
			SatisfyAll(HaveField("Op", "ListPriceableAttributes"),
				HaveField("Path", "/api/v1/external/services/billing-it-compute/priceable-attributes")),
			SatisfyAll(HaveField("Op", "GetServiceRateCard"),
				HaveField("Path", "/api/v1/external/services/billing-it-compute/rate-cards/USD")),
		))
		Expect(stub.Requests()).To(HaveEach(SatisfyAll(HaveField("Method", http.MethodGet),
			HaveField("Failed", false), HaveField("Authorization", "Bearer "+billingStubToken))))
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})

	It("prices VMaaS and CaaS catalog List/Get through the configured provider", func(ctx context.Context) {
		instanceTypeID := createComputeInstanceTypeFixture(ctx)
		instanceType, err := privatev1.NewInstanceTypesClient(tool.InternalView().AdminConn()).Get(ctx,
			privatev1.InstanceTypesGetRequest_builder{Id: instanceTypeID}.Build())
		Expect(err).ToNot(HaveOccurred())
		instanceTypeName := instanceType.GetObject().GetMetadata().GetName()
		bmitID := createCatalogItemBareMetalInstanceTypeFixture(ctx, "shared")
		bmit, err := privatev1.NewBareMetalInstanceTypesClient(tool.InternalView().AdminConn()).Get(ctx,
			privatev1.BareMetalInstanceTypesGetRequest_builder{Id: bmitID}.Build())
		Expect(err).ToNot(HaveOccurred())
		bmitName := bmit.GetObject().GetMetadata().GetName()

		from := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
		to := time.Date(2026, time.December, 31, 0, 0, 0, 0, time.UTC)
		scenario := billingRateCardScenario(instanceTypeName)
		scenario.Accounts = accountScenario().Accounts
		computeCard := scenario.Services[0].Rates["USD"]
		computeCard.EffectiveFrom, computeCard.EffectiveTo = &from, &to
		scenario.Services[0].Rates["USD"] = computeCard
		scenario.Services = append(scenario.Services, billingfake.ServiceSpec{
			ID: "billing-it-cluster", Name: "cluster",
			Attributes: []billing.PriceableAttribute{
				{ID: "billing-it-node-count", Name: "node_count"},
				{ID: "billing-it-baremetal-type", Name: "baremetal_instance_type"},
			},
			Rates: map[string]billingfake.RateCardSpec{"USD": {
				EffectiveFrom: &from, EffectiveTo: &to,
				Rows: []billing.RateRow{
					{DimensionID: "billing-it-node-count", PriceMethod: "QUANTITY", UnitRate: "0.01",
						AttributeValues: []billing.AttributeValue{{Name: "node_count", Value: "3"},
							{Name: "baremetal_instance_type", Value: bmitName}}},
					{DimensionID: "billing-it-baremetal-type", PriceMethod: "QUANTITY", UnitRate: "0.05",
						AttributeValues: []billing.AttributeValue{{Name: "node_count", Value: "3"},
							{Name: "baremetal_instance_type", Value: bmitName}}},
				},
			}},
		})
		stub.SetScenario(scenario)

		identity := createCatalogItemTenantAdminIdentityFixture(ctx)
		tenant, tenantAdminConn := identity.TenantID, identity.Conn
		account := findAccount(ctx, accounts[0].Name)
		Expect(account.GetStatus().GetBaseCurrency()).To(BeEmpty(), "M360 supplies catalog currency through its rate cards")
		assignment, err := privatev1.NewTenantBillingAssignmentsClient(tool.InternalView().AdminConn()).Create(ctx,
			privatev1.TenantBillingAssignmentsCreateRequest_builder{
				Object: privatev1.TenantBillingAssignment_builder{
					Metadata: privatev1.Metadata_builder{Name: "billing-" + uuid.New(), Tenant: tenant}.Build(),
					Spec: privatev1.TenantBillingAssignmentSpec_builder{
						BillingAccount: privatev1.BillingAccountReference_builder{Id: account.GetId()}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(assignment.GetObject().GetStatus().GetConnectionState()).To(Equal(
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED))

		computeTemplate := createComputeInstanceTemplateFixture(ctx, nil, nil)
		computeItem := createComputeInstanceCatalogItemFixture(ctx, tool.ExternalView().AdminConn(),
			publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: auth.SharedTenant}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: computeTemplate}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
						Editable: publicv1.EditableInstanceTypeReferenceField_builder{
							DefaultValue: publicv1.InstanceTypeReference_builder{Id: instanceTypeID, Name: instanceTypeName, Shared: true}.Build(),
						}.Build(),
					}.Build(),
				}.Build(),
			}.Build())

		clusterVersion := createCatalogItemClusterVersionFixture(ctx, "4.20.0")
		clusterTemplate := createCatalogItemClusterTemplateFixture(ctx, privatev1.ClusterTemplateSpecDefaults_builder{
			Version: privatev1.ClusterVersionReference_builder{Id: clusterVersion}.Build(),
		}.Build(), nil)
		clusterItem := createClusterCatalogItemFixture(ctx, tool.ExternalView().AdminConn(),
			publicv1.ClusterCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName(), Tenant: auth.SharedTenant}.Build(),
				Template:  publicv1.ClusterTemplateReference_builder{Id: clusterTemplate}.Build(),
				Published: true,
				Fields: publicv1.ClusterCatalogItemFields_builder{
					Version: publicv1.ClusterVersionReferenceFieldPolicy_builder{
						Locked: publicv1.ClusterVersionReference_builder{Id: clusterVersion, Shared: true}.Build(),
					}.Build(),
					NodeSets: publicv1.ClusterNodeSetMapPolicy_builder{
						Locked: publicv1.ClusterNodeSetMap_builder{Items: map[string]*publicv1.ClusterCatalogNodeSet{
							"workers": publicv1.ClusterCatalogNodeSet_builder{Size: 3,
								BareMetal: publicv1.ClusterBareMetalWorkers_builder{InstanceType: publicv1.BareMetalInstanceTypeReference_builder{Id: bmitID, Name: bmitName, Shared: true}.Build()}.Build(),
							}.Build(),
						}}.Build(),
					}.Build(),
				}.Build(),
			}.Build())

		computeItems := publicv1.NewComputeInstanceCatalogItemsClient(tenantAdminConn)
		clusterItems := publicv1.NewClusterCatalogItemsClient(tenantAdminConn)
		beforeRateLookups := stub.Succeeded("GetServiceRateCard")
		beforeCurrencyLookups := stub.Succeeded("ListServiceRateCardCurrencies")
		computeFilter := new(fmt.Sprintf("this.id == %q", computeItem.GetId()))
		computeList, err := computeItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{Filter: computeFilter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(computeList.GetItems()).To(HaveLen(1))
		computePricing := computeList.GetItems()[0].GetPricing()
		Expect(computePricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(computePricing.GetCurrencyCode()).To(Equal("USD"))
		Expect(computePricing.GetComponents()).To(HaveLen(1))
		Expect(computePricing.GetComponents()[0].GetAmount()).To(Equal("0.00125"))
		Expect(computePricing.GetComponents()[0].GetUnit()).To(Equal("second"))
		Expect(computePricing.GetAsOf()).ToNot(BeNil())
		Expect(computePricing.GetEffectiveFrom().AsTime()).To(Equal(from))
		Expect(computePricing.GetEffectiveTo().AsTime()).To(Equal(to))

		computeGet, err := computeItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: computeItem.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(computeGet.GetObject().GetPricing().GetStatus()).To(Equal(
			publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		clusterFilter := new(fmt.Sprintf("this.id == %q", clusterItem.GetId()))
		clusterList, err := clusterItems.List(ctx, publicv1.ClusterCatalogItemsListRequest_builder{Filter: clusterFilter}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(clusterList.GetItems()).To(HaveLen(1))
		clusterPricing := clusterList.GetItems()[0].GetPricing()
		Expect(clusterPricing.GetStatus()).To(Equal(publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		Expect(clusterPricing.GetCurrencyCode()).To(Equal("USD"))
		Expect(clusterPricing.GetComponents()).To(HaveLen(2))
		Expect(clusterPricing.GetComponents()).To(ConsistOf(
			SatisfyAll(HaveField("Amount", "0.01"), HaveField("Unit", "second")),
			SatisfyAll(HaveField("Amount", "0.05"), HaveField("Unit", "second")),
		))
		clusterGet, err := clusterItems.Get(ctx, publicv1.ClusterCatalogItemsGetRequest_builder{Id: clusterItem.GetId()}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(clusterGet.GetObject().GetPricing().GetStatus()).To(Equal(
			publicv1.CatalogPricingStatus_CATALOG_PRICING_STATUS_CURRENT))
		// One uncached resolution per item; each Get reuses the quote its List retained.
		Expect(stub.Succeeded("GetServiceRateCard") - beforeRateLookups).To(Equal(2))
		Expect(stub.Succeeded("ListServiceRateCardCurrencies") - beforeCurrencyLookups).To(Equal(2))

		By("rendering the catalog price through the tenant CLI")
		homeDir, err := tool.NewCLIHomeDir()
		Expect(err).ToNot(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(homeDir)).To(Succeed()) })
		_, stderr, exitCode := tool.LoginCLI(ctx, homeDir, identity.Username, identity.Password)
		Expect(exitCode).To(Equal(0), "login: %s", stderr)
		computeOut, stderr, exitCode := tool.RunCLI(ctx, homeDir, "get", "computeinstancecatalogitem",
			computeItem.GetMetadata().GetName())
		Expect(exitCode).To(Equal(0), "get compute: %s", stderr)
		Expect(computeOut).To(ContainSubstring("PRICE"))
		Expect(computeOut).To(ContainSubstring("CURRENT USD"))
		Expect(computeOut).To(ContainSubstring("instance_type=0.00125/second"))
		Expect(computeOut).To(ContainSubstring("(may vary)"))
		clusterOut, stderr, exitCode := tool.RunCLI(ctx, homeDir, "get", "clustercatalogitem",
			clusterItem.GetMetadata().GetName())
		Expect(exitCode).To(Equal(0), "get cluster: %s", stderr)
		Expect(clusterOut).To(ContainSubstring("CURRENT USD"))
		Expect(clusterOut).To(ContainSubstring("node_count=0.01/second"))
		Expect(clusterOut).To(ContainSubstring("baremetal_instance_type=0.05/second"))
		describeOut, stderr, exitCode := tool.RunCLI(ctx, homeDir, "describe", "computeinstancecatalogitem",
			computeItem.GetMetadata().GetName())
		Expect(exitCode).To(Equal(0), "describe compute: %s", stderr)
		Expect(describeOut).To(ContainSubstring("PRICING"))
		Expect(describeOut).To(ContainSubstring("Status:          CURRENT"))
		Expect(describeOut).To(ContainSubstring("Currency:        USD"))
		Expect(describeOut).To(ContainSubstring("instance_type  0.00125/second"))
		Expect(describeOut).To(ContainSubstring("Price may vary:  Yes"))
		Expect(describeOut).To(ContainSubstring("Effective:       2026-01-01 to 2026-12-31"))

		jsonOut, stderr, exitCode := tool.RunCLI(ctx, homeDir, "get", "computeinstancecatalogitem",
			computeItem.GetMetadata().GetName(), "-o", "json")
		Expect(exitCode).To(Equal(0), "get compute json: %s", stderr)
		var payload map[string]any
		Expect(json.Unmarshal([]byte(jsonOut), &payload)).To(Succeed())
		pricing, ok := payload["pricing"].(map[string]any)
		Expect(ok).To(BeTrue(), "the CLI must keep the API pricing schema: %s", jsonOut)
		Expect(pricing).To(HaveKeyWithValue("status", "CATALOG_PRICING_STATUS_CURRENT"))
		Expect(pricing).To(HaveKeyWithValue("currency_code", "USD"))
		Expect(pricing).To(HaveKey("price_may_vary"))
		Expect(pricing).To(HaveKey("as_of"))
		components, ok := pricing["components"].([]any)
		Expect(ok).To(BeTrue())
		Expect(components).To(HaveLen(1))
		Expect(components[0]).To(SatisfyAll(
			HaveKeyWithValue("attribute", "instance_type"),
			HaveKeyWithValue("amount", "0.00125"),
			HaveKeyWithValue("unit", "second"),
		))
		for _, forbidden := range []string{
			"external_billing_account_id", "correlation_id", "provider_account_reference",
		} {
			Expect(jsonOut).ToNot(ContainSubstring(forbidden))
		}

		encoded, err := protojson.Marshal(computePricing)
		Expect(err).ToNot(HaveOccurred())
		for _, providerID := range []string{"billing-it-compute", "billing-it-instance-type", accounts[0].ID,
			accounts[0].ExternalID, "external_billing_account_id"} {
			Expect(string(encoded)).ToNot(ContainSubstring(providerID))
		}

		_, hiddenAdminConn := createCatalogItemTenantAdminFixture(ctx)
		hiddenItem := createComputeInstanceCatalogItemFixture(ctx, hiddenAdminConn,
			publicv1.ComputeInstanceCatalogItem_builder{
				Metadata:  publicv1.Metadata_builder{Name: resourceFixtureName()}.Build(),
				Template:  publicv1.ComputeInstanceTemplateReference_builder{Id: computeTemplate}.Build(),
				Published: true,
				Fields: publicv1.ComputeInstanceCatalogItemFields_builder{
					InstanceType: publicv1.InstanceTypeReferenceFieldPolicy_builder{
						Locked: publicv1.InstanceTypeReference_builder{Id: instanceTypeID, Name: instanceTypeName, Shared: true}.Build(),
					}.Build(),
				}.Build(),
			}.Build())
		beforeHiddenGet := stub.Succeeded("GetServiceRateCard")
		beforeHiddenCurrencyList := stub.Succeeded("ListServiceRateCardCurrencies")
		_, err = computeItems.Get(ctx, publicv1.ComputeInstanceCatalogItemsGetRequest_builder{Id: hiddenItem.GetId()}.Build())
		expectCatalogItemStatusCode(err, codes.NotFound)
		hiddenList, err := computeItems.List(ctx, publicv1.ComputeInstanceCatalogItemsListRequest_builder{
			Filter: new(fmt.Sprintf("this.id == %q", hiddenItem.GetId())),
		}.Build())
		Expect(err).ToNot(HaveOccurred())
		Expect(hiddenList.GetItems()).To(BeEmpty())
		Expect(stub.Succeeded("GetServiceRateCard")).To(Equal(beforeHiddenGet))
		Expect(stub.Succeeded("ListServiceRateCardCurrencies")).To(Equal(beforeHiddenCurrencyList))
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})

	It("is UNAVAILABLE when the stub provider fails its health check", func(ctx context.Context) {
		stub.SetScenario(billingfake.Scenario{Failures: map[string]billingfake.Failure{
			"HealthCheck": {Reason: billing.ReasonUnavailable, Status: 503}}})
		Eventually(ctx, func(g Gomega) {
			object, err := billingStubStatus(ctx)
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(object.GetState()).To(Equal(privatev1.BillingProviderState_BILLING_PROVIDER_STATE_UNAVAILABLE))
			g.Expect(object.GetMessage()).To(Equal("billing provider account API is unavailable"))
		}, time.Minute, time.Second).Should(Succeed())
		// A failed HealthCheck the stub served proves the probe reached it, not a config or TLS rejection.
		Expect(stub.Requests()).To(ContainElement(SatisfyAll(HaveField("Op", "HealthCheck"),
			HaveField("Failed", true))))
		Expect(stub.Writes()).To(BeEmpty())
		expectCleanLog(ctx)
	})
})
