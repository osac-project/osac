import { type ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
import { act, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { PluginDescriptorsContext } from '@osac/extensions';
import type { PluginDescriptor } from '@osac/extensions';
import { ServiceTier } from '@osac/types';
import {
  AddOnOperatorSchema,
  BillingProviderState,
  BillingProviderStatusSchema,
} from '@osac/types/private';
import type { UserRole } from '@osac/ui-components/shellTypes';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

vi.mock('./StorageRoutes', () => ({
  StorageRoutes: () => <h1>Storage routes</h1>,
}));

vi.mock('react-svg', () => ({
  ReactSVG: () => <svg aria-hidden="true" />,
}));

const pluginRouteThrows = vi.hoisted(() => ({ value: false }));
const pluginRouteLoadFails = vi.hoisted(() => ({ value: false }));
const loadRemote = vi.hoisted(() => vi.fn());

vi.mock('@module-federation/runtime', () => ({ loadRemote }));

const PluginRoute = () => {
  if (pluginRouteThrows.value) {
    throw new Error('private route failure');
  }
  return <h1>Plugin route</h1>;
};

import { AppShell } from './AppShell';

const TestPluginDescriptors = ({
  descriptors,
  children,
}: {
  descriptors: PluginDescriptor[];
  children: ReactNode;
}) => {
  return (
    <PluginDescriptorsContext.Provider value={{ descriptors, isLoading: false }}>
      {children}
    </PluginDescriptorsContext.Provider>
  );
};

const renderAppShell = (
  entry: string,
  role: UserRole = 'admin',
  enabledServices: ServiceTier[] = [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS],
  descriptors: PluginDescriptor[] = [],
  transportOverrides?: MockTransportOverrides,
) =>
  renderWithProviders(
    <TestPluginDescriptors descriptors={descriptors}>
      <AppShell logout={vi.fn().mockResolvedValue(undefined)} />
    </TestPluginDescriptors>,
    {
      apiFixtures: {
        enabledServices,
        privateAddOnOperators: [
          create(AddOnOperatorSchema, { id: 'alpha', title: 'Operator alpha' }),
        ],
        privateInstanceTypes: [],
        privateBaremetalInstanceTypes: [],
      },
      transportOverrides,
      routerEntries: [entry],
      session: { role, tenantId: 'tenant-1' },
    },
  );

const pluginDescriptor: PluginDescriptor = {
  apiVersion: 'osac.ui.plugin.v1',
  id: 'inventory',
  name: 'Inventory',
  extensions: [
    {
      id: 'inventory:0',
      type: 'osac.ui.extension.v1.Route',
      properties: {
        path: '/extensions/inventory',
        component: { $codeRef: 'App' },
      },
    },
    {
      id: 'inventory:1',
      type: 'osac.ui.extension.v1.NavigationLink',
      properties: {
        id: 'inventory',
        label: 'Inventory',
        path: '/extensions/inventory',
        allowedRoles: ['tenant-admin'],
      },
    },
  ],
};

const stubFundedSpendStatus = () =>
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          scope: 'SPEND_STATUS_SCOPE_TENANT',
          tenant: 'tenant-1',
          funding_mode: 'SPEND_FUNDING_MODE_PREPAID_WALLET',
          balance: { amount: '18.40', currency: 'USD' },
          state: 'SPEND_STATE_FUNDED',
          provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE',
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      ),
    ),
  );

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('AppShell', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  beforeEach(() => {
    pluginRouteThrows.value = false;
    pluginRouteLoadFails.value = false;
    loadRemote.mockReset();
    loadRemote.mockImplementation(() => {
      if (pluginRouteLoadFails.value) {
        return Promise.reject(new Error('private route import failure'));
      }
      return Promise.resolve({ default: PluginRoute });
    });
  });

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
    expect(screen.queryByRole('heading', { name: 'Spend status' })).not.toBeInTheDocument();
  });

  it('shows an unauthorized billing page to tenant admins', async () => {
    renderAppShell('/admin/billing', 'tenant-admin');

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Billing', level: 1 })).not.toBeInTheDocument();
  });

  it('routes provider admins to the tenants page', async () => {
    const onTenantList = vi.fn(() => ({ items: [], size: 0, total: 0 }));
    renderAppShell('/admin/tenants', 'admin', undefined, [], { onTenantList });

    expect(await screen.findByRole('heading', { name: 'Tenants', level: 1 })).toBeInTheDocument();
    await waitFor(() => {
      expect(onTenantList).toHaveBeenCalled();
    });
  });

  it.each(['tenant-user', 'tenant-admin', 'tenant-idp-manager'] as const)(
    'shows an unauthorized tenants page to %s without querying tenants',
    async (role) => {
      const onTenantList = vi.fn(() => ({ items: [], size: 0, total: 0 }));
      renderAppShell('/admin/tenants', role, undefined, [], { onTenantList });

      expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
      expect(screen.queryByRole('heading', { name: 'Tenants' })).not.toBeInTheDocument();
      expect(onTenantList).not.toHaveBeenCalled();
    },
  );

  it('guards tenant subroutes for non-admin roles', async () => {
    const onTenantList = vi.fn(() => ({ items: [], size: 0, total: 0 }));
    renderAppShell('/admin/tenants/create', 'tenant-user', undefined, [], { onTenantList });

    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Register tenant' })).not.toBeInTheDocument();
    expect(onTenantList).not.toHaveBeenCalled();
  });

  it('shows the spend status panel on the admin billing page only when billing is configured', async () => {
    renderAppShell('/admin/billing', 'admin', undefined, [], {
      onBillingProviderStatusGet: () => ({
        object: create(BillingProviderStatusSchema, {
          state: BillingProviderState.AVAILABLE,
          providerKey: 'm360',
        }),
      }),
    });

    expect(await screen.findByRole('heading', { name: 'Spend status' })).toBeInTheDocument();
    expect(screen.getByText('Spend status is read live from M360')).toBeInTheDocument();
  });

  it('routes tenant admins to their own spend status page', async () => {
    stubFundedSpendStatus();
    renderAppShell('/tenant/spend-status', 'tenant-admin');

    expect(
      await screen.findByRole('heading', { name: 'Spend status', level: 1 }),
    ).toBeInTheDocument();
    expect(await screen.findByRole('article', { name: 'Spend status' })).toBeInTheDocument();
    expect(await screen.findByText('Funded')).toBeInTheDocument();
    expect(screen.getByText('18.40 USD')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'Unauthorized' })).not.toBeInTheDocument();
  });

  it('does not register the spend status route for tenant users — falls through to default', async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    renderAppShell('/tenant/spend-status', 'tenant-user');

    expect(await screen.findByRole('heading', { name: 'Catalog' })).toBeInTheDocument();
    expect(
      screen.queryByRole('heading', { name: 'Spend status', level: 1 }),
    ).not.toBeInTheDocument();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('does not register the spend status route for admins — falls through to default', async () => {
    renderAppShell('/tenant/spend-status', 'admin');

    expect(await screen.findByRole('heading', { name: 'Tenants' })).toBeInTheDocument();
    expect(
      screen.queryByRole('heading', { name: 'Spend status', level: 1 }),
    ).not.toBeInTheDocument();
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

  it.each(['admin', 'tenant-idp-manager', 'tenant-admin', 'tenant-user'] as UserRole[])(
    'keeps a plugin route directly accessible to %s regardless of its navigation roles',
    async (role) => {
      renderAppShell('/extensions/inventory', role, undefined, [pluginDescriptor]);

      expect(await screen.findByRole('heading', { name: 'Plugin route' })).toBeInTheDocument();
    },
  );

  it('keeps a plugin lazy component stable while its initial module load is suspended', async () => {
    let resolvePluginModule: ((module: { default: typeof PluginRoute }) => void) | undefined;
    loadRemote.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolvePluginModule = resolve;
        }),
    );

    renderAppShell('/extensions/inventory', 'tenant-user', undefined, [pluginDescriptor]);

    expect(await screen.findByLabelText('Loading route')).toBeInTheDocument();
    expect(loadRemote).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolvePluginModule?.({ default: PluginRoute });
      await Promise.resolve();
    });

    expect(await screen.findByRole('heading', { name: 'Plugin route' })).toBeInTheDocument();
    expect(loadRemote).toHaveBeenCalledTimes(1);
  });

  it('shows a safe route-local error when a plugin module import fails', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    pluginRouteLoadFails.value = true;

    renderAppShell('/extensions/inventory', 'tenant-user', undefined, [pluginDescriptor]);

    expect(await screen.findByText('Unexpected error occurred')).toBeInTheDocument();
    expect(consoleError).toHaveBeenCalledWith('OSAC UI plugin extension failed', {
      pluginId: 'inventory',
      extensionId: 'inventory:0',
      stage: 'load or render route extension',
      error: expect.objectContaining({ message: 'private route import failure' }) as Error,
    });
  });

  it('shows a safe route-local error when a plugin module import stalls', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    vi.useFakeTimers();
    loadRemote.mockImplementation(() => new Promise(() => undefined));

    renderAppShell('/extensions/inventory', 'tenant-user', undefined, [pluginDescriptor]);

    expect(screen.getByLabelText('Loading route')).toBeInTheDocument();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });

    expect(screen.getByText('Unexpected error occurred')).toBeInTheDocument();
    expect(consoleError).toHaveBeenCalledWith('OSAC UI plugin extension failed', {
      pluginId: 'inventory',
      extensionId: 'inventory:0',
      stage: 'load or render route extension',
      error: expect.objectContaining({
        message: 'Federated module load timed out after 10000 ms',
      }) as Error,
    });
  });

  it('shows a safe route-local error when a plugin component render fails', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    pluginRouteThrows.value = true;

    renderAppShell('/extensions/inventory', 'tenant-user', undefined, [pluginDescriptor]);

    expect(await screen.findByText('Unexpected error occurred')).toBeInTheDocument();
    expect(consoleError).toHaveBeenCalledWith('OSAC UI plugin extension failed', {
      pluginId: 'inventory',
      extensionId: 'inventory:0',
      stage: 'load or render route extension',
      error: expect.objectContaining({ message: 'private route failure' }) as Error,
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
