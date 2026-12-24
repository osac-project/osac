import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { type CatalogPricingInput, CatalogPricingInputSchema } from '@osac/types/private';

import { findCatalogItemId, groupCatalogPricingInputsByItem } from './catalogPricingInputLookup';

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

describe('groupCatalogPricingInputsByItem', () => {
  it('aggregates values by catalog item and service without sharing another item values', () => {
    const groups = groupCatalogPricingInputsByItem([
      create(CatalogPricingInputSchema, {
        service: 'compute_instance',
        dimension: 'instance_type',
        value: 'm6i.large',
        catalogItems: [
          { id: 'vm-1', name: 'small', title: 'Small VM' },
          { id: 'vm-2', name: 'large', title: 'Large VM' },
        ],
      }),
      create(CatalogPricingInputSchema, {
        service: 'compute_instance',
        dimension: 'instance_type',
        value: 'c7i.large',
        catalogItems: [{ id: 'vm-1', name: 'small', title: 'Small VM' }],
      }),
      create(CatalogPricingInputSchema, {
        service: 'cluster',
        dimension: 'node_count',
        value: '3',
        catalogItems: [{ id: 'cluster-1', name: 'basic', title: 'Basic cluster' }],
      }),
    ]);

    expect(groups).toHaveLength(3);
    expect(groups.find((group) => group.catalogItem?.id === 'vm-1')).toMatchObject({
      service: 'compute_instance',
      dimensions: [
        {
          dimension: 'instance_type',
          values: [
            { value: 'm6i.large', acceptsAnyValue: false },
            { value: 'c7i.large', acceptsAnyValue: false },
          ],
        },
      ],
    });
    expect(groups.find((group) => group.catalogItem?.id === 'vm-2')?.dimensions[0].values).toEqual([
      { value: 'm6i.large', acceptsAnyValue: false },
    ]);
    expect(groups.find((group) => group.catalogItem?.id === 'cluster-1')?.service).toBe('cluster');
  });

  it('preserves dimensions without an associated catalog item', () => {
    expect(
      groupCatalogPricingInputsByItem([
        create(CatalogPricingInputSchema, {
          service: 'cluster',
          dimension: 'node_count',
          value: '3',
        }),
      ]),
    ).toMatchObject([
      {
        service: 'cluster',
        catalogItem: undefined,
        dimensions: [{ dimension: 'node_count', values: [{ value: '3', acceptsAnyValue: false }] }],
      },
    ]);
  });
});
