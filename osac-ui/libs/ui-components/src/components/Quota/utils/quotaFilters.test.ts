import { describe, expect, it } from 'vitest';

import { ServiceTier } from '@osac/types';

import { enabledQuotaLimitRequestsFilter, pendingQuotaLimitRequestsFilter } from './quotaFilters';

describe('quota request filters', () => {
  it('excludes the dimensions of a disabled service tier', () => {
    const filter = enabledQuotaLimitRequestsFilter('tenant1', [ServiceTier.VMAAS]);

    expect(filter).toContain('this.metadata.tenant == "tenant1"');
    expect(filter).toContain('!this.spec.dimension.startsWith("bare_metal.")');
    expect(filter).toContain('!this.spec.dimension.startsWith("caas.")');
    expect(filter).not.toContain('!this.spec.dimension.startsWith("compute.")');
  });

  it('keeps the pending state in the badge filter', () => {
    const filter = pendingQuotaLimitRequestsFilter('tenant1', [ServiceTier.VMAAS]);

    expect(filter).toContain('this.metadata.tenant == "tenant1"');
    expect(filter).toContain('this.status.state == 1');
    expect(filter).toContain('!this.spec.dimension.startsWith("bare_metal.")');
  });
});
