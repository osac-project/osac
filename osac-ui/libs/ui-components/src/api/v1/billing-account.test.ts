import { create } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import {
  billingAccountAvailabilityLabel,
  billingAccountStateLabel,
  isBillingAccountSelectable,
  isValidBillingAccount,
  tenantBillingAssignmentStateLabel,
  validBillingAccounts,
} from './billing-account';

const t = ((key: string) => key) as TFunction;

const account = (id: string, displayName?: string) =>
  create(BillingAccountSchema, { id, status: { displayName } });

describe('isValidBillingAccount', () => {
  it('requires a display name', () => {
    expect(isValidBillingAccount(account('a', 'Production'))).toBe(true);
    expect(isValidBillingAccount(account('b'))).toBe(false);
  });

  it('treats a whitespace-only name as missing', () => {
    expect(isValidBillingAccount(account('c', '   '))).toBe(false);
    expect(isValidBillingAccount(account('d', ' Production '))).toBe(true);
  });
});

describe('validBillingAccounts', () => {
  it('keeps only accounts with a display name, in order', () => {
    const valid = [account('a', 'Alpha'), account('c', 'Gamma')];
    expect(validBillingAccounts([valid[0], account('b', ' '), valid[1], account('d')])).toEqual(
      valid,
    );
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

describe('isBillingAccountSelectable', () => {
  it('allows an active account only when it is not already linked', () => {
    expect(isBillingAccountSelectable(BillingAccountState.ACTIVE, false)).toBe(true);
    expect(isBillingAccountSelectable(BillingAccountState.ACTIVE, true)).toBe(false);
  });

  it.each([BillingAccountState.INACTIVE, BillingAccountState.UNKNOWN, undefined])(
    'does not allow non-active account state %s',
    (state) => {
      expect(isBillingAccountSelectable(state, false)).toBe(false);
    },
  );
});

describe('billingAccountAvailabilityLabel', () => {
  it('labels an already-linked active account', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.ACTIVE, true, t)).toBe(
      'Already linked',
    );
  });

  it('labels an inactive account with text', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.INACTIVE, false, t)).toBe(
      'Billing account inactive',
    );
  });

  it('labels an inactive account as inactive even if it is already linked', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.INACTIVE, true, t)).toBe(
      'Billing account inactive',
    );
  });

  it('labels an unknown or absent state with text', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.UNKNOWN, false, t)).toBe(
      'Billing account state unknown',
    );
    expect(billingAccountAvailabilityLabel(undefined, false, t)).toBe(
      'Billing account state unknown',
    );
  });

  it('does not add a disabled-state label to an available account', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.ACTIVE, false, t)).toBeUndefined();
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
