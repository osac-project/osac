import { describe, expect, it } from 'vitest';

import { apiQueryKey } from './types';

describe('apiQueryKey normalization', () => {
  it('returns only the route when no other args are given', () => {
    expect(apiQueryKey('v1/compute_instances')).toEqual(['v1/compute_instances']);
  });

  it('strips undefined pathParams', () => {
    expect(apiQueryKey('v1/compute_instances', undefined)).toEqual(['v1/compute_instances']);
  });

  it('strips empty array pathParams', () => {
    expect(apiQueryKey('v1/compute_instances', [])).toEqual(['v1/compute_instances']);
  });

  it('strips empty object queryParams', () => {
    expect(apiQueryKey('v1/compute_instances', undefined, {})).toEqual(['v1/compute_instances']);
  });

  it('strips undefined queryParams', () => {
    expect(apiQueryKey('v1/compute_instances', undefined, undefined)).toEqual([
      'v1/compute_instances',
    ]);
  });

  it('preserves non-empty pathParams', () => {
    expect(apiQueryKey('v1/compute_instances', ['abc'])).toEqual(['v1/compute_instances', ['abc']]);
  });

  it('preserves non-empty queryParams', () => {
    expect(apiQueryKey('v1/compute_instances', undefined, { filter: 'active' })).toEqual([
      'v1/compute_instances',
      undefined,
      { filter: 'active' },
    ]);
  });

  it('preserves both non-empty pathParams and queryParams', () => {
    expect(apiQueryKey('v1/compute_instances', ['abc'], { filter: 'active' })).toEqual([
      'v1/compute_instances',
      ['abc'],
      { filter: 'active' },
    ]);
  });

  it('strips trailing empty queryParams with non-empty pathParams', () => {
    expect(apiQueryKey('v1/compute_instances', ['abc'], {})).toEqual([
      'v1/compute_instances',
      ['abc'],
    ]);
  });

  it('produces the same key for empty and undefined queryParams', () => {
    expect(apiQueryKey('v1/clusters', undefined, {})).toEqual(
      apiQueryKey('v1/clusters', undefined, undefined),
    );
  });

  it('keeps catalog pricing input filters in a private route key', () => {
    expect(
      apiQueryKey('v1/private/billing/catalog_pricing_inputs', undefined, {
        filter: 'this.service == "compute_instance"',
      }),
    ).toEqual([
      'v1/private/billing/catalog_pricing_inputs',
      undefined,
      { filter: 'this.service == "compute_instance"' },
    ]);
  });

  it('keeps all rate-card lookup filters in a private route key without normalization', () => {
    expect(
      apiQueryKey('v1/private/billing/provider_rate_card_items', undefined, {
        service: 'compute_instance',
        currencyCode: ' usd ',
        tenantId: 'tenant-1',
      }),
    ).toEqual([
      'v1/private/billing/provider_rate_card_items',
      undefined,
      { service: 'compute_instance', currencyCode: ' usd ', tenantId: 'tenant-1' },
    ]);
  });
});
