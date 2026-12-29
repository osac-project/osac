import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import {
  CatalogItemPricingSchema,
  CatalogPriceComponentSchema,
  CatalogPricingStatus,
  ComputeInstanceCatalogItemSchema,
} from '@osac/types';

import VMCatalogItemDetailPage from './VMCatalogItemDetailPage';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('VMCatalogItemDetailPage', () => {
  it('loads a VM catalog item and renders its resource-specific details', async () => {
    const item = create(ComputeInstanceCatalogItemSchema, {
      id: 'catalog-vm',
      metadata: { name: 'catalog-vm', tenant: 'test-tenant' },
      fields: {},
      pricing: create(CatalogItemPricingSchema, {
        status: CatalogPricingStatus.CURRENT,
        currencyCode: 'USD',
        components: [
          create(CatalogPriceComponentSchema, {
            id: 'vm-rate-component-id',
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
      <Routes>
        <Route path="/catalog/vm/:id" element={<VMCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/vm/catalog-vm'],
        apiFixtures: { catalogItems: [item] },
      },
    );

    expect(
      await screen.findByRole('heading', { name: 'catalog-vm', level: 1 }),
    ).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Overview' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Configuration' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Access & Initial run' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Storage' })).toBeInTheDocument();
    expect(screen.getByText('$4.25/hr · $3,102.50/mo per instance')).toBeInTheDocument();
    expect(screen.queryByText('vm-rate-component-id')).not.toBeInTheDocument();
  });
});
