import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { BillingAccountState, TenantBillingAssignmentConnectionState } from '@osac/types/private';

import { billingAccountStatusLabel, billingAssignmentStatusLabel } from './billingStatusLabel';

const t = ((key: string) => key) as TFunction;

describe('billingAccountStatusLabel', () => {
  it.each([
    [BillingAccountState.ACTIVE, 'ready', 'Active'],
    [BillingAccountState.INACTIVE, 'failed', 'Inactive'],
    [BillingAccountState.UNKNOWN, 'unspecified', 'Unknown'],
    [undefined, 'unspecified', 'Unknown'],
  ])('maps state %s to %s with text "%s"', (state, status, text) => {
    expect(billingAccountStatusLabel(state, t)).toEqual({ status, text });
  });
});

describe('billingAssignmentStatusLabel', () => {
  it.each([
    [TenantBillingAssignmentConnectionState.PENDING, 'progressing', 'Billing pending'],
    [TenantBillingAssignmentConnectionState.CONNECTED, 'ready', 'Billing connected'],
    [TenantBillingAssignmentConnectionState.FAILED, 'failed', 'Billing account not linked'],
    [undefined, 'unspecified', 'Billing not linked yet'],
  ])('maps connection state %s to %s with text "%s"', (state, status, text) => {
    expect(billingAssignmentStatusLabel(state, t)).toEqual({ status, text });
  });
});
