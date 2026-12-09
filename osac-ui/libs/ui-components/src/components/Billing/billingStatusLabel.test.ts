import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { BillingAccountState } from '@osac/types/private';

import { billingAccountStatusLabel } from './billingStatusLabel';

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
