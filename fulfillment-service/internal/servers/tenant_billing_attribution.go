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
	"errors"
	"fmt"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"

	"github.com/osac-project/osac/fulfillment-service/internal/database"
	"github.com/osac-project/osac/fulfillment-service/internal/database/dao"
	privatev1 "github.com/osac-project/osac/proto/gen/osac/private/v1"
)

const billingTenantAttributionLockKey = `hashtextextended('osac/billing-tenant-attribution',0)`

// TenantBillingAttribution reads and sets the billing account attributed to a tenant. The assignment, rate-card and
// billing-account servers share it, so they apply the same rules.
type TenantBillingAttribution struct {
	bindings *dao.GenericDAO[*privatev1.TenantBillingAssignment]
	accounts *dao.GenericDAO[*privatev1.BillingAccount]
	tenants  *dao.GenericDAO[*privatev1.Tenant]
}

type TenantBillingAttributionBuilder struct {
	bindings *dao.GenericDAO[*privatev1.TenantBillingAssignment]
	accounts *dao.GenericDAO[*privatev1.BillingAccount]
	tenants  *dao.GenericDAO[*privatev1.Tenant]
}

func NewTenantBillingAttribution() *TenantBillingAttributionBuilder {
	return &TenantBillingAttributionBuilder{}
}

// SetBindings sets the inventory-visibility assignment DAO, so a foreign current assignment is still detected. This is
// mandatory.
func (b *TenantBillingAttributionBuilder) SetBindings(
	value *dao.GenericDAO[*privatev1.TenantBillingAssignment]) *TenantBillingAttributionBuilder {
	b.bindings = value
	return b
}

// SetAccounts sets the billing account DAO. This is mandatory.
func (b *TenantBillingAttributionBuilder) SetAccounts(
	value *dao.GenericDAO[*privatev1.BillingAccount]) *TenantBillingAttributionBuilder {
	b.accounts = value
	return b
}

// SetTenants sets the tenant DAO. This is mandatory.
func (b *TenantBillingAttributionBuilder) SetTenants(
	value *dao.GenericDAO[*privatev1.Tenant]) *TenantBillingAttributionBuilder {
	b.tenants = value
	return b
}

// Build validates that the bindings, accounts and tenants DAOs were all set and returns the configured component.
func (b *TenantBillingAttributionBuilder) Build() (result *TenantBillingAttribution, err error) {
	if b.bindings == nil {
		err = errors.New("bindings is mandatory")
		return
	}
	if b.accounts == nil {
		err = errors.New("accounts is mandatory")
		return
	}
	if b.tenants == nil {
		err = errors.New("tenants is mandatory")
		return
	}
	result = &TenantBillingAttribution{bindings: b.bindings, accounts: b.accounts, tenants: b.tenants}
	return
}

// currentAssignmentPredicate completes `<alias>.data` in SQL to select a current, not yet closed, assignment. Every
// lookup of the current assignment uses it, so they cannot disagree.
const currentAssignmentPredicate = "->'status'->>'effective_to_timestamp' is null"

// connectedToActiveAccount reports whether an assignment is CONNECTED to an ACTIVE billing account, the only state
// in which the account's attribution token is attributed to the tenant.
func connectedToActiveAccount(connectionState, accountState string) bool {
	return connectionState == privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED.String() &&
		accountState == privatev1.BillingAccountState_BILLING_ACCOUNT_STATE_ACTIVE.String()
}

// ActiveAssignments reads the tenant's zero or one active assignment across all scopes.
func (a *TenantBillingAttribution) ActiveAssignments(ctx context.Context, tenantID string,
) ([]*privatev1.TenantBillingAssignment, error) {
	page, err := a.bindings.List().SetLimit(1).SetFilter(fmt.Sprintf(
		"this.metadata.tenant == %q && !has(this.status.effective_to_timestamp)", tenantID)).Do(ctx)
	if err != nil {
		return nil, err
	}
	items := page.GetItems()
	// The count and page are separate statements. Do not proceed on conflicting evidence.
	if int(page.GetTotal()) != len(items) {
		return nil, errAssignChanged
	}
	return items, nil
}

// ConnectedActiveAccount returns the tenant's assignment and its billing account when the tenant has one live
// assignment CONNECTED to a live account. Otherwise it returns nils.
func (a *TenantBillingAttribution) ConnectedActiveAccount(ctx context.Context, tenantID string,
) (*privatev1.TenantBillingAssignment, *privatev1.BillingAccount, error) {
	assignments, err := a.ActiveAssignments(ctx, tenantID)
	if err != nil {
		return nil, nil, err
	}
	if len(assignments) != 1 || !billingResourceLive(assignments[0].GetMetadata()) ||
		assignments[0].GetStatus().GetConnectionState() !=
			privatev1.TenantBillingAssignmentConnectionState_TENANT_BILLING_ASSIGNMENT_CONNECTION_STATE_CONNECTED {
		return nil, nil, nil
	}
	accountID := assignments[0].GetSpec().GetBillingAccount().GetId()
	if accountID == "" {
		return nil, nil, nil
	}
	stored, err := a.accounts.Get().SetId(accountID).Do(ctx)
	if err != nil {
		var missing *dao.ErrNotFound
		if errors.As(err, &missing) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	account := stored.GetObject()
	if !billingResourceLive(account.GetMetadata()) {
		return nil, nil, nil
	}
	return assignments[0], account, nil
}

// LockAttribution takes the transaction-scoped lock that serializes tenant billing attribution.
func (a *TenantBillingAttribution) LockAttribution(ctx context.Context) error {
	tx, err := database.TxFromContext(ctx)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `select pg_advisory_xact_lock(`+billingTenantAttributionLockKey+`)`)
	return err
}

// PersistExternalBillingID stores externalBillingAccountID on the tenant spec, or clears it when it is empty.
func (a *TenantBillingAttribution) PersistExternalBillingID(ctx context.Context, tenant *privatev1.Tenant,
	externalBillingAccountID string) error {
	if tenant.GetSpec().GetExternalBillingId() == externalBillingAccountID {
		return nil
	}
	updated := proto.Clone(tenant).(*privatev1.Tenant)
	if updated.GetSpec() == nil {
		updated.SetSpec(&privatev1.TenantSpec{})
	}
	if externalBillingAccountID == "" {
		updated.GetSpec().ClearExternalBillingId()
	} else {
		updated.GetSpec().SetExternalBillingId(externalBillingAccountID)
	}
	// The tenant field is bounded, the provider token is not, and this direct DAO write
	// bypasses request validation: reject a token the tenant cannot hold.
	if err := protovalidate.Validate(updated); err != nil {
		return err
	}
	_, err := a.tenants.Update().SetObject(updated).Do(ctx)
	return err
}
