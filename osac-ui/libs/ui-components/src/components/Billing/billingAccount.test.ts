import { create } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import {
  BILLING_ACCOUNT_LIST_FILTER,
  billingAccountDisplayName,
  billingAccountStateLabel,
  tenantBillingAssignmentStateLabel,
} from './billingAccount';

const t = ((key: string, options?: Record<string, string>) =>
  options
    ? Object.entries(options).reduce(
        (text, [name, value]) => text.replace(`{{${name}}}`, value),
        key,
      )
    : key) as TFunction;

const account = (id: string, displayName?: string, state = BillingAccountState.ACTIVE) =>
  create(BillingAccountSchema, { id, status: { displayName, state } });

describe('BILLING_ACCOUNT_LIST_FILTER', () => {
  it('asks the server for named accounts and active accounts', () => {
    expect(BILLING_ACCOUNT_LIST_FILTER).toBe(
      '(this.status.display_name != "" || this.status.state == 1)',
    );
  });
});

describe('billingAccountDisplayName', () => {
  it('uses the full account ID for an active account without a label', () => {
    expect(billingAccountDisplayName(account('account-id-without-truncation', '  '), t)).toBe(
      'Unnamed billing account (account-id-without-truncation)',
    );
  });

  it('preserves a provided display name', () => {
    expect(billingAccountDisplayName(account('a', 'Production'), t)).toBe('Production');
  });
});

describe('billingAccountStateLabel', () => {
  it.each([
    [BillingAccountState.ACTIVE, 'Active'],
    [BillingAccountState.INACTIVE, 'Inactive'],
    [BillingAccountState.UNKNOWN, 'Unknown'],
    [undefined, 'Unknown'],
  ])('labels state %s with only the state word %s', (state, label) => {
    expect(billingAccountStateLabel(state, t)).toBe(label);
  });
});

describe('tenantBillingAssignmentStateLabel', () => {
  it.each([
    [TenantBillingAssignmentConnectionState.PENDING, 'Billing pending'],
    [TenantBillingAssignmentConnectionState.CONNECTED, 'Billing connected'],
    [TenantBillingAssignmentConnectionState.FAILED, 'Billing account not linked'],
    [TenantBillingAssignmentConnectionState.UNSPECIFIED, 'Billing not linked yet'],
  ])('labels assignment state %s', (state, label) => {
    expect(tenantBillingAssignmentStateLabel(state, t)).toBe(label);
  });

  it('uses the not-linked label when state is absent', () => {
    expect(tenantBillingAssignmentStateLabel(undefined, t)).toBe('Billing not linked yet');
  });
});
