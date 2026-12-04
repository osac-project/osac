import { create } from '@bufbuild/protobuf';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ServiceTier } from '@osac/types';
import { AddOnOperatorSchema } from '@osac/types/private';
import type { UserRole } from '@osac/ui-components/shellTypes';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

vi.mock('./StorageRoutes', () => ({
  StorageRoutes: () => <h1>Storage routes</h1>,
}));

vi.mock('react-svg', () => ({
  ReactSVG: () => <svg aria-hidden="true" />,
}));

import { AppShell } from './AppShell';

const renderAppShell = (
  entry: string,
  role: UserRole = 'admin',
  enabledServices: ServiceTier[] = [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS],
) =>
  renderWithProviders(<AppShell logout={vi.fn().mockResolvedValue(undefined)} />, {
    apiFixtures: {
      enabledServices,
      privateAddOnOperators: [
        create(AddOnOperatorSchema, { id: 'alpha', title: 'Operator alpha' }),
      ],
      privateInstanceTypes: [],
      privateBaremetalInstanceTypes: [],
    },
    routerEntries: [entry],
    session: { role, tenantId: 'tenant-1' },
  });

describe('AppShell', () => {
  it('routes provider admins to operator inventory and detail', async () => {
    renderAppShell('/admin/infrastructure/add-on-operators');
    expect(await screen.findByRole('heading', { name: 'Add-on operators' })).toBeInTheDocument();
    expect(await screen.findByRole('link', { name: 'Operator alpha' })).toBeInTheDocument();
  });

  it.each(['tenant-admin', 'tenant-user'] as const)(
    'shows an unauthorized operator page for %s',
    async (role) => {
      renderAppShell('/admin/infrastructure/add-on-operators/alpha', role);
      expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
      expect(screen.queryByRole('heading', { name: 'Operator alpha' })).not.toBeInTheDocument();
    },
  );

  it('shows an unauthorized operator inventory to tenant admins', async () => {
    renderAppShell('/admin/infrastructure/add-on-operators', 'tenant-admin');

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Operator alpha' })).not.toBeInTheDocument();
  });

  it('routes provider admins to the billing page', async () => {
    renderAppShell('/admin/billing');

    expect(await screen.findByRole('heading', { name: 'Billing', level: 1 })).toBeInTheDocument();
    expect(await screen.findByText('Billing is not configured')).toBeInTheDocument();
  });

  it('shows an unauthorized billing page to tenant admins', async () => {
    renderAppShell('/admin/billing', 'tenant-admin');

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Billing', level: 1 })).not.toBeInTheDocument();
  });

  it('renders the storage route through the admin shell', async () => {
    renderAppShell('/admin/infrastructure/storage/backends');

    expect(await screen.findByRole('heading', { name: 'Storage routes' })).toBeInTheDocument();
  });

  it('renders the subnets list route through the tenant shell', async () => {
    renderAppShell('/networking/subnets', 'tenant-admin');

    expect(await screen.findByRole('heading', { name: 'Subnets' })).toBeInTheDocument();
  });

  it('renders the subnet create route through the tenant shell', async () => {
    renderAppShell('/networking/subnets/create', 'tenant-admin');

    expect(await screen.findByRole('heading', { name: 'Create subnet' })).toBeInTheDocument();
  });

  it('renders the instance type list route through the admin shell', async () => {
    renderAppShell('/admin/infrastructure/instance-types');

    expect(await screen.findByRole('heading', { name: 'Instance types' })).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByText('No instance types found')).toBeInTheDocument();
    });
  });

  it('renders the instance type create shell through the admin shell', async () => {
    renderAppShell('/admin/infrastructure/instance-types/create');

    expect(
      await screen.findByRole('heading', { name: 'Create instance type' }),
    ).toBeInTheDocument();
  });

  it('renders the bare metal instance type list route through the admin shell', async () => {
    renderAppShell('/admin/infrastructure/baremetal-instance-types');

    expect(
      await screen.findByRole('heading', { name: 'Bare metal instance types' }),
    ).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByText('No bare metal instance types found')).toBeInTheDocument();
    });
  });

  it('does not render VM routes for admin — falls through to default', async () => {
    renderAppShell('/vms', 'admin');

    expect(screen.queryByRole('heading', { name: /virtual machines/i })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
  });

  it('does not render cluster routes for admin — falls through to default', async () => {
    renderAppShell('/clusters', 'admin');

    expect(screen.queryByRole('heading', { name: /clusters/i })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
  });

  it('does not render bare metal routes for admin — falls through to default', async () => {
    renderAppShell('/bare-metal', 'admin');

    expect(screen.queryByRole('heading', { name: /bare metal/i })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
  });

  it('does not render volume routes for admin — falls through to default', async () => {
    renderAppShell('/storage/volumes', 'admin');

    expect(screen.queryByRole('heading', { name: /volumes/i })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
  });

  it('does not render volume routes for tenant-user — falls through to default', async () => {
    renderAppShell('/storage/volumes', 'tenant-user');

    expect(screen.queryByRole('heading', { name: /volumes/i })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Catalog' })).toBeInTheDocument();
  });

  it('does not register catalog create route for tenant-user', async () => {
    renderAppShell('/catalog/vm/create', 'tenant-user');

    await waitFor(() => {
      expect(
        screen.queryByRole('heading', { name: 'Create VM Catalog Item' }),
      ).not.toBeInTheDocument();
    });
  });

  it('does not register catalog edit route for tenant-user', async () => {
    renderAppShell('/catalog/vm/item-1/edit', 'tenant-user');

    expect(await screen.findByRole('heading', { name: 'Catalog' })).toBeInTheDocument();
  });

  it.each([
    '/catalog/vms/item-1/launch',
    '/catalog/clusters/item-1/launch',
    '/catalog/bare-metal/item-1/launch',
  ])('does not register catalog launch route for admin: %s', async (path) => {
    renderAppShell(path, 'admin');

    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
  });

  it.each(['tenant-admin', 'tenant-user'] as const)(
    'registers the VM catalog launch route for %s',
    async (role) => {
      renderAppShell('/catalog/vms/item-1/launch', role);

      expect(
        await screen.findByRole('heading', { name: 'VM catalog item not found' }),
      ).toBeInTheDocument();
    },
  );

  it.each([
    { path: '/catalog/vms/item-1', title: 'VM catalog item not found' },
    { path: '/catalog/clusters/item-1', title: 'Cluster catalog item not found' },
    { path: '/catalog/bare-metal/item-1', title: 'Bare metal catalog item not found' },
  ])('routes $path to its resource-specific catalog detail page', async ({ path, title }) => {
    renderAppShell(path);

    expect(await screen.findByRole('heading', { name: title })).toBeInTheDocument();
  });

  it.each([
    {
      path: '/vms/vm-1',
      service: ServiceTier.VMAAS,
      label: 'Virtual Machine',
    },
    {
      path: '/clusters/cluster-1',
      service: ServiceTier.CAAS,
      label: 'Cluster',
    },
    {
      path: '/bare-metal/instance-1',
      service: ServiceTier.BMAAS,
      label: 'Bare Metal',
    },
    {
      path: '/catalog/vms',
      service: ServiceTier.VMAAS,
      label: 'Virtual Machine',
    },
    {
      path: '/catalog/vms/item-1',
      service: ServiceTier.VMAAS,
      label: 'Virtual Machine',
    },
    {
      path: '/catalog/clusters/item-1/launch',
      service: ServiceTier.CAAS,
      label: 'Cluster',
    },
    {
      path: '/catalog/bare-metal',
      service: ServiceTier.BMAAS,
      label: 'Bare Metal',
    },
  ])(
    'shows a service-unavailable page for a disabled $label route',
    async ({ path, service, label }) => {
      renderAppShell(
        path,
        'tenant-user',
        [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS].filter(
          (enabledService) => enabledService !== service,
        ),
      );

      expect(
        await screen.findByRole('heading', { name: 'Service unavailable' }),
      ).toBeInTheDocument();
      expect(
        screen.getByText(`The ${label} service is not enabled on this server.`),
      ).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'Go to catalog' })).toBeInTheDocument();
    },
  );
});
