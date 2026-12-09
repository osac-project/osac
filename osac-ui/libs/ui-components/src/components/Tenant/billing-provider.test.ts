import { describe, expect, it } from 'vitest';

import { billingProviderDisplayName } from './billing-provider';

describe('billingProviderDisplayName', () => {
  it('uses the provider display name for M360', () => {
    expect(billingProviderDisplayName('m360')).toBe('M360');
  });

  it('preserves unknown provider keys', () => {
    expect(billingProviderDisplayName('future-provider')).toBe('future-provider');
  });
});
