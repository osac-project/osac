import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import { TenantSchema, TenantsDeleteResponseSchema } from '@osac/types/private';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';
import { createMockConnectTransport } from '@osac/ui-components/test-utils/createMockConnectTransport';

import TenantListPage from './TenantListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const liveTenant = create(TenantSchema, {
  id: 'tenant-live',
  metadata: { name: 'live-tenant' },
  spec: {},
});

const deletedTenant = create(TenantSchema, {
  id: 'tenant-deleted',
  metadata: { name: 'deleted-tenant' },
  spec: {},
});

const hidesDeletedTenants = (filter?: string) =>
  (filter ?? '').includes('this.metadata.deletion_timestamp == null');

const rowFor = (name: string) => screen.queryByRole('row', { name: new RegExp(name) });

describe('TenantListPage after deleting a tenant', () => {
  beforeEach(() => {
    localStorage.clear();
    localStorage.setItem(getViewTypePrefKey('tenants'), 'list');
  });

  it('drops the tenant from the list without a manual refresh', async () => {
    const tenants = [liveTenant, deletedTenant];
    const deleted = new Set<string>();
    const transport = createMockConnectTransport(
      { tenants },
      {
        // Like the backend, an accepted deletion leaves the tenant as a tombstone
        // until its finalizers finish, so the list keeps returning it unless the
        // request excludes deleted records.
        onTenantList: (req) => {
          const items = tenants.filter(
            (tenant) => !hidesDeletedTenants(req.filter) || !deleted.has(tenant.id),
          );
          return { items, size: items.length, total: items.length };
        },
        onTenantDelete: (req) => {
          deleted.add(req.id ?? '');
          return create(TenantsDeleteResponseSchema);
        },
      },
    );
    const { user } = renderWithProviders(<TenantListPage />, { transport });

    expect(await screen.findByRole('row', { name: /deleted-tenant/ })).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Actions for deleted-tenant' }));
    expect(screen.getByRole('menuitem', { name: 'View details' })).toBeInTheDocument();
    await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
    await user.click(await screen.findByRole('button', { name: /^Delete$/i }));

    await waitFor(() => expect(rowFor('deleted-tenant')).not.toBeInTheDocument());
    expect(rowFor('live-tenant')).toBeInTheDocument();
  });
});
