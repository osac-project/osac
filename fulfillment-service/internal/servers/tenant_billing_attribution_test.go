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
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	"github.com/osac-project/osac/fulfillment-service/internal/testing/billingfake"
	"github.com/osac-project/osac/fulfillment-service/internal/uuid"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

var _ = Describe("Tenant billing attribution", func() {
	// tenant is fresh for each spec, because committed rows persist across specs and
	// ConnectedActiveAccount needs exactly one active assignment for its tenant.
	var tenant string
	// observed is at microsecond precision, which the billing tables store.
	observed := timestamppb.New(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))

	BeforeEach(func() {
		Expect(suiteTx.End(ctx)).To(Succeed())
		suiteTx = nil
		ctx = database.TxManagerIntoContext(context.Background(), tm)
		tenant = "attribution-" + uuid.New()
		_, err := testPool.Exec(ctx, `insert into tenants (id, name, tenant, creator, data)
			values ($1, $1, $1, 'system', '{}') on conflict do nothing`, tenant)
		Expect(err).ToNot(HaveOccurred())
	})

	newDAOs := func() (
		*dao.GenericDAO[*privatev1.TenantBillingAssignment],
		*dao.GenericDAO[*privatev1.BillingAccount],
		*dao.GenericDAO[*privatev1.Tenant],
	) {
		bindings, err := dao.NewGenericDAO[*privatev1.TenantBillingAssignment]().SetLogger(logger).
			SetTableName("tenant_billing_assignments").SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
		Expect(err).ToNot(HaveOccurred())
		accounts, err := dao.NewGenericDAO[*privatev1.BillingAccount]().SetLogger(logger).
			SetTableName("billing_accounts").SetTenancyLogic(billingAccountsTenancy{}).Build()
		Expect(err).ToNot(HaveOccurred())
		tenants, err := dao.NewGenericDAO[*privatev1.Tenant]().SetLogger(logger).
			SetTenancyLogic(billingAssignmentTenancy{inventory: true}).Build()
		Expect(err).ToNot(HaveOccurred())
		return bindings, accounts, tenants
	}

	newAttribution := func() *TenantBillingAttribution {
		bindings, accounts, tenants := newDAOs()
		attribution, err := NewTenantBillingAttribution().
			SetBindings(bindings).
			SetAccounts(accounts).
			SetTenants(tenants).
			Build()
		Expect(err).ToNot(HaveOccurred())
		return attribution
	}

	seedAccount := func(attribution *TenantBillingAttribution, id string) {
		name, err := billingAccountName(id)
		Expect(err).ToNot(HaveOccurred())
		_, err = database.WithNewTx(ctx, func(c context.Context) (struct{}, error) {
			_, err := attribution.accounts.Create().SetObject(privatev1.BillingAccount_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name: name, Tenant: "system", Creator: "system",
				}.Build(),
				Status: privatev1.BillingAccountStatus_builder{
					ProviderKey:               billingfake.Key,
					ProviderAccountReference:  "ref-" + id,
					ExternalBillingAccountId:  proto.String("token-" + id),
					State:                     privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE,
					StateObservationTimestamp: observed,
				}.Build(),
			}.Build()).Do(c)
			return struct{}{}, err
		})
		Expect(err).ToNot(HaveOccurred())
	}

	seedConnectedAssignment := func(attribution *TenantBillingAttribution, id, accountID string) {
		name, err := billingAccountName(accountID)
		Expect(err).ToNot(HaveOccurred())
		_, err = database.WithNewTx(ctx, func(c context.Context) (struct{}, error) {
			_, err := attribution.bindings.Create().SetObject(privatev1.TenantBillingAssignment_builder{
				Id: id,
				Metadata: privatev1.Metadata_builder{
					Name: id, Tenant: tenant, Creator: "system",
					Annotations: map[string]string{"osac.openshift.io/tenant": tenant},
				}.Build(),
				Spec: privatev1.TenantBillingAssignmentSpec_builder{
					BillingAccount: privatev1.BillingAccountReference_builder{Id: accountID, Name: name}.Build(),
				}.Build(),
				Status: privatev1.TenantBillingAssignmentStatus_builder{
					ConnectionState:        privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED,
					EffectiveFromTimestamp: observed,
				}.Build(),
			}.Build()).Do(c)
			return struct{}{}, err
		})
		Expect(err).ToNot(HaveOccurred())
	}

	connectedActiveAccount := func(attribution *TenantBillingAttribution) (
		*privatev1.TenantBillingAssignment, *privatev1.BillingAccount) {
		var assignment *privatev1.TenantBillingAssignment
		var account *privatev1.BillingAccount
		_, err := database.WithNewTx(ctx, func(c context.Context) (struct{}, error) {
			var err error
			assignment, account, err = attribution.ConnectedActiveAccount(c, tenant)
			return struct{}{}, err
		})
		Expect(err).ToNot(HaveOccurred())
		return assignment, account
	}

	It("requires the bindings, accounts and tenants DAOs", func() {
		bindings, accounts, tenants := newDAOs()
		_, err := NewTenantBillingAttribution().SetAccounts(accounts).SetTenants(tenants).Build()
		Expect(err).To(MatchError("bindings is mandatory"))
		_, err = NewTenantBillingAttribution().SetBindings(bindings).SetTenants(tenants).Build()
		Expect(err).To(MatchError("accounts is mandatory"))
		_, err = NewTenantBillingAttribution().SetBindings(bindings).SetAccounts(accounts).Build()
		Expect(err).To(MatchError("tenants is mandatory"))
	})

	It("fails without a transaction in the context", func() {
		attribution := newAttribution()
		_, err := attribution.ActiveAssignments(context.Background(), tenant)
		Expect(err).To(HaveOccurred())
		Expect(attribution.LockAttribution(context.Background())).To(HaveOccurred())
	})

	It("returns the connected assignment and its live account", func() {
		attribution := newAttribution()
		accountID, assignmentID := uuid.New(), uuid.New()
		seedAccount(attribution, accountID)
		seedConnectedAssignment(attribution, assignmentID, accountID)

		assignment, account := connectedActiveAccount(attribution)
		Expect(assignment.GetId()).To(Equal(assignmentID))
		Expect(account.GetId()).To(Equal(accountID))
	})

	It("returns no account when the assignment's account is deleted", func() {
		attribution := newAttribution()
		accountID := uuid.New()
		seedAccount(attribution, accountID)
		_, err := testPool.Exec(ctx, `update billing_accounts set deletion_timestamp = now() where id = $1`, accountID)
		Expect(err).ToNot(HaveOccurred())
		seedConnectedAssignment(attribution, uuid.New(), accountID)

		assignment, account := connectedActiveAccount(attribution)
		Expect(assignment).To(BeNil())
		Expect(account).To(BeNil())
	})
})
