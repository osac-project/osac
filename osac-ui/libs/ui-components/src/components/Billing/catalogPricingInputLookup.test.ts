import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { type CatalogPricingInput, CatalogPricingInputSchema } from '@osac/types/private';

import { findCatalogItemId } from './catalogPricingInputLookup';

const input = (
  service: string,
  catalogItems: { id: string; name: string }[],
): CatalogPricingInput =>
  create(CatalogPricingInputSchema, {
    service,
    catalogItems,
  });

describe('findCatalogItemId', () => {
  it('resolves a catalog item by service and name', () => {
    expect(
      findCatalogItemId(
        [input('compute_instance', [{ id: 'vm-1', name: 'small' }])],
        'compute_instance',
        'small',
      ),
    ).toBe('vm-1');
  });

  it('does not resolve names from another service', () => {
    expect(
      findCatalogItemId(
        [input('cluster', [{ id: 'cluster-1', name: 'small' }])],
        'compute_instance',
        'small',
      ),
    ).toBeUndefined();
  });

  it('treats the same item repeated across input rows as one match', () => {
    expect(
      findCatalogItemId(
        [
          input('compute_instance', [{ id: 'vm-1', name: 'small' }]),
          input('compute_instance', [{ id: 'vm-1', name: 'small' }]),
        ],
        'compute_instance',
        'small',
      ),
    ).toBe('vm-1');
  });

  it('returns no id when a name is ambiguous or missing', () => {
    const duplicateNames = [
      input('compute_instance', [{ id: 'vm-1', name: 'small' }]),
      input('compute_instance', [{ id: 'vm-2', name: 'small' }]),
    ];

    expect(findCatalogItemId(duplicateNames, 'compute_instance', 'small')).toBeUndefined();
    expect(findCatalogItemId(duplicateNames, 'compute_instance', 'large')).toBeUndefined();
  });
});
