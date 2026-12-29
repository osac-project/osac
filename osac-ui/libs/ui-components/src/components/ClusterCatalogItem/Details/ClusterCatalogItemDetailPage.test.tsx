import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  CatalogItemPricingSchema,
  CatalogPriceComponentSchema,
  CatalogPricingStatus,
  ClusterCatalogItemSchema,
} from '@osac/types';

import ClusterCatalogItemDetailPage from './ClusterCatalogItemDetailPage';
import { renderWithProviders } from '../../../test-utils/TestProviders';

describe('ClusterCatalogItemDetailPage', () => {
  it('loads a cluster catalog item and renders its resource-specific details', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'test-tenant' },
      fields: {},
      pricing: create(CatalogItemPricingSchema, {
        status: CatalogPricingStatus.CURRENT,
        currencyCode: 'USD',
        components: [
          create(CatalogPriceComponentSchema, {
            id: 'cluster-rate-component-id',
            attribute: 'nodes',
            amount: '0.0011805555555555556',
            unit: 'second',
            description: 'Cluster nodes',
          }),
        ],
        asOf: { seconds: BigInt(Date.UTC(2026, 11, 23) / 1000), nanos: 0 },
      }),
    });

    renderWithProviders(
      <Routes>
        <Route path="/catalog/cluster/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/cluster/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
      },
    );

    expect(
      await screen.findByRole('heading', { name: 'catalog-cluster', level: 1 }),
    ).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Overview' })).toBeInTheDocument();
    expect(screen.getByText('Configuration')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Storage' })).not.toBeInTheDocument();
    expect(screen.getByText('$4.25/hr · $3,102.50/mo per instance')).toBeInTheDocument();
    expect(screen.queryByText('cluster-rate-component-id')).not.toBeInTheDocument();
  });

  it('shows stored operator names without fetching operator metadata', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'test-tenant' },
      fields: {
        version: {
          behavior: {
            case: 'editable',
            value: { defaultValue: { id: 'version-1', name: '4-18-0' } },
          },
        },
        addOnOperators: {
          behavior: {
            case: 'editable',
            value: {
              defaultValue: {
                items: [
                  { id: 'later', name: 'later-name' },
                  { id: 'unavailable', name: 'stored-name' },
                ],
              },
            },
          },
        },
      },
    });
    const onList = vi.fn(() => ({ items: [], size: 0, total: 0 }));

    renderWithProviders(
      <Routes>
        <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/clusters/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
        session: { role: 'tenant-user' },
        transportOverrides: { onAddOnOperatorList: onList },
      },
    );

    expect(await screen.findByText('later-name')).toBeInTheDocument();
    expect(screen.getByText('stored-name')).toBeInTheDocument();
    expect(screen.getAllByText('Editable')).toHaveLength(2);
    const versionTerm = screen.getByText('Cluster version').closest('dt');
    const operatorTerm = screen.getByText('Add-on operators').closest('dt');
    expect(operatorTerm?.className).toBe(versionTerm?.className);
    expect(operatorTerm?.nextElementSibling?.className).toBe(
      versionTerm?.nextElementSibling?.className,
    );
    expect(operatorTerm?.nextElementSibling?.querySelector('.pf-v6-l-flex')?.className).toBe(
      versionTerm?.nextElementSibling?.querySelector('.pf-v6-l-flex')?.className,
    );
    expect(operatorTerm?.nextElementSibling).toHaveTextContent('Editable');
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
    expect(onList).not.toHaveBeenCalled();
  });

  it('shows Edit only when the update method and item scope allow it', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'test-tenant' },
    });
    const denied = vi.fn(() => ({ object: { status: { allowed: false } } }));
    renderWithProviders(
      <Routes>
        <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/clusters/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
        session: { role: 'tenant-admin' },
        transportOverrides: { onSelfSubjectAccessReview: denied },
      },
    );
    await waitFor(() => expect(denied).toHaveBeenCalled());
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
  });

  it('hides Edit for a tenant admin outside the item scope', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'another-tenant' },
    });
    renderWithProviders(
      <Routes>
        <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/clusters/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
        session: { role: 'tenant-admin', tenantId: 'test-tenant' },
      },
    );

    expect(await screen.findByRole('heading', { name: 'catalog-cluster' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
  });
});
