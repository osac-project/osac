import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  BareMetalInstanceCatalogItemSchema,
  CatalogItemPricingSchema,
  CatalogPriceComponentSchema,
  CatalogPricingStatus,
  ClusterCatalogItemSchema,
  ComputeInstanceCatalogItemSchema,
} from '@osac/types';

import CatalogItemCard from './CatalogItemCard';
import { renderWithProviders } from '../../test-utils/TestProviders';

const resourceLookups = {
  diskImages: [],
  computeInstanceTypes: [],
  bareMetalInstanceTypes: [],
  clusterVersions: [],
};

describe('CatalogItemCard pricing', () => {
  it('shows pricing for a VM catalog card', () => {
    const item = create(ComputeInstanceCatalogItemSchema, {
      id: 'vm-item',
      metadata: { name: 'vm-item', tenant: 'tenant-a' },
      title: 'VM item',
      published: true,
      pricing: create(CatalogItemPricingSchema, {
        status: CatalogPricingStatus.CURRENT,
        currencyCode: 'USD',
        components: [
          create(CatalogPriceComponentSchema, {
            id: 'private-rate-component-id',
            attribute: 'compute',
            amount: '0.0011805555555555556',
            unit: 'second',
            description: 'Compute',
          }),
        ],
        asOf: { seconds: BigInt(Date.UTC(2026, 11, 23) / 1000), nanos: 0 },
      }),
    });

    renderWithProviders(
      <CatalogItemCard
        item={item}
        selection={{ selected: false, onSelect: () => undefined }}
        resourceLookups={resourceLookups}
      />,
    );

    expect(screen.getByText('Rate')).toBeInTheDocument();
    expect(screen.getByText('$4.25/hr · $3,102.50/mo per instance')).toBeInTheDocument();
    expect(screen.queryByText('private-rate-component-id')).not.toBeInTheDocument();
  });

  it('keeps bare-metal catalog cards without pricing', () => {
    const item = create(BareMetalInstanceCatalogItemSchema, {
      id: 'bare-metal-item',
      metadata: { name: 'bare-metal-item', tenant: 'tenant-a' },
      title: 'Bare metal item',
      published: true,
    });

    renderWithProviders(
      <CatalogItemCard
        item={item}
        selection={{ selected: false, onSelect: () => undefined }}
        resourceLookups={resourceLookups}
      />,
    );

    expect(screen.queryByText('Rate')).not.toBeInTheDocument();
    expect(screen.queryByText('Price unavailable')).not.toBeInTheDocument();
  });

  it('shows pricing for a cluster catalog card', () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'cluster-item',
      metadata: { name: 'cluster-item', tenant: 'tenant-a' },
      title: 'Cluster item',
      published: true,
      pricing: create(CatalogItemPricingSchema, {
        status: CatalogPricingStatus.CURRENT,
        currencyCode: 'USD',
        components: [
          create(CatalogPriceComponentSchema, {
            id: 'private-cluster-rate-component-id',
            attribute: 'nodes',
            amount: '0.001',
            unit: 'second',
            description: 'Cluster nodes',
          }),
        ],
      }),
    });

    renderWithProviders(
      <CatalogItemCard
        item={item}
        selection={{ selected: false, onSelect: () => undefined }}
        resourceLookups={resourceLookups}
      />,
    );

    expect(screen.getByText('$3.60/hr · $2,628.00/mo per instance')).toBeInTheDocument();
    expect(screen.queryByText('private-cluster-rate-component-id')).not.toBeInTheDocument();
  });
});
