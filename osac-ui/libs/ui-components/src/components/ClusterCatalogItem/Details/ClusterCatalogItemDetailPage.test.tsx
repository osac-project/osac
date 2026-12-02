import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  AddOnOperatorSchema,
  type AddOnOperatorsListRequest,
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
  });

  it('resolves only referenced operator metadata and falls back to stored names', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'test-tenant' },
      fields: {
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
    const onList = vi.fn((request: AddOnOperatorsListRequest) => {
      expect(request.filter).toContain('this.id in ["later", "unavailable"]');
      return {
        items: [create(AddOnOperatorSchema, { id: 'later', title: 'Later operator' })],
        size: 1,
        total: 1,
      };
    });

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

    expect(await screen.findByText('Later operator')).toBeInTheDocument();
    expect(screen.getByText('stored-name')).toBeInTheDocument();
    expect(screen.getByText('Editable')).toBeInTheDocument();
    expect(
      screen.getByRole('heading', { name: 'Add-on operators' }).closest('.pf-v6-l-split'),
    ).toContainElement(screen.getByText('Editable'));
    expect(screen.queryByRole('button', { name: 'Edit' })).not.toBeInTheDocument();
    expect(onList).toHaveBeenCalledOnce();
  });

  it('places the cluster version policy beside its title', async () => {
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
      },
    });

    renderWithProviders(
      <Routes>
        <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/clusters/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
      },
    );

    const versionHeading = await screen.findByRole('heading', { name: 'Cluster version' });
    const operatorHeading = screen.getByRole('heading', { name: 'Add-on operators' });
    const versionRow = versionHeading.closest('.pf-v6-l-split');
    const operatorRow = operatorHeading.closest('.pf-v6-l-split');

    expect(versionHeading.className).toBe(operatorHeading.className);
    expect(versionRow?.className).toBe(operatorRow?.className);
    expect(versionRow?.lastElementChild).toHaveTextContent('Editable');
    expect(operatorRow?.lastElementChild).toHaveTextContent('Editable');
  });

  it('retains stored operator names during a metadata error and retries the read', async () => {
    const item = create(ClusterCatalogItemSchema, {
      id: 'catalog-cluster',
      metadata: { name: 'catalog-cluster', tenant: 'test-tenant' },
      fields: {
        addOnOperators: {
          behavior: { case: 'locked', value: { items: [{ id: 'gpu', name: 'stored-gpu' }] } },
        },
      },
    });
    let attempts = 0;
    const { user } = renderWithProviders(
      <Routes>
        <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      </Routes>,
      {
        routerEntries: ['/catalog/clusters/catalog-cluster'],
        apiFixtures: { clusterCatalogItems: [item] },
        transportOverrides: {
          onAddOnOperatorList: () => {
            attempts += 1;
            if (attempts === 1) {
              throw new ConnectError('lookup unavailable', Code.Unavailable);
            }
            return {
              items: [create(AddOnOperatorSchema, { id: 'gpu', title: 'GPU operator' })],
              size: 1,
              total: 1,
            };
          },
        },
      },
    );

    expect(await screen.findByText('stored-gpu')).toBeInTheDocument();
    expect(await screen.findByText('Could not load operator details')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByText('GPU operator')).toBeInTheDocument();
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
