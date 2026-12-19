import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import type { ExternalIP, NATGateway, SecurityGroup, Subnet, VirtualNetwork } from '@osac/types';
import { ExternalIPState, SecurityGroupState, SubnetState, VirtualNetworkState } from '@osac/types';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';

import { VirtualNetworksListPage } from './VirtualNetworksListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const virtualNetworks = [
  {
    id: 'vn-1',
    metadata: { name: 'vn-prod' },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
  },
  {
    id: 'vn-2',
    metadata: { name: 'vn-dev' },
    spec: { ipv4Cidr: '10.1.0.0/16' },
    status: { state: VirtualNetworkState.PENDING },
  },
] as VirtualNetwork[];

const subnets = [
  {
    id: 'subnet-1',
    metadata: { name: 'subnet-a' },
    spec: { virtualNetwork: { id: 'vn-1' }, ipv4Cidr: '10.0.1.0/24' },
    status: { state: SubnetState.READY },
  },
] as Subnet[];

const securityGroups = [
  {
    id: 'sg-1',
    metadata: { name: 'sg-web' },
    spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
    status: { state: SecurityGroupState.READY },
  },
] as unknown as SecurityGroup[];

const natGateways = [
  {
    id: 'nat-1',
    metadata: { name: 'nat-egress' },
    spec: { virtualNetwork: { id: 'vn-1' }, externalIp: { id: 'eip-1' } },
  },
] as NATGateway[];

const externalIps = [
  {
    id: 'eip-1',
    metadata: { name: 'eip-1' },
    status: {
      state: ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED,
      attached: false,
      address: '203.0.113.10',
    },
  },
] as ExternalIP[];

const renderPage = (
  overrides?: {
    virtualNetworks?: VirtualNetwork[];
    natGateways?: NATGateway[];
    onNatGatewayList?: (req: unknown) => void;
    onSubnetList?: (req: unknown) => void;
    onSecurityGroupList?: (req: unknown) => void;
  },
  routerEntries?: string[],
) =>
  renderWithProviders(<VirtualNetworksListPage />, {
    apiFixtures: {
      virtualNetworks: overrides?.virtualNetworks ?? virtualNetworks,
      subnets,
      securityGroups,
      natGateways: overrides?.natGateways ?? natGateways,
      externalIps,
    },
    transportOverrides: {
      onNatGatewayList: overrides?.onNatGatewayList,
      onSubnetList: overrides?.onSubnetList,
      onSecurityGroupList: overrides?.onSecurityGroupList,
    },
    routerEntries,
  });

const getTableCellByLabel = (row: HTMLElement, label: string) => {
  const cell = within(row)
    .getAllByRole('cell')
    .find((c) => c.getAttribute('data-label') === label);
  expect(cell).toBeDefined();
  return cell as HTMLElement;
};

describe('VirtualNetworksListPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('renders the section label, title, and create button', async () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Virtual networks' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create virtual network' })).toBeInTheDocument();
    await screen.findByRole('link', { name: 'vn-prod' });
  });

  it('renders virtual network names as details links', async () => {
    renderPage();

    expect(await screen.findByRole('link', { name: 'vn-prod' })).toHaveAttribute(
      'href',
      '/networking/virtual-networks/vn-1',
    );
  });

  it('shows the owning tenant for identically named networks and a fallback when absent', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage({
      virtualNetworks: [
        {
          id: 'vn-tenant-a',
          metadata: { name: 'default', tenant: 'tenant-a' },
          spec: { ipv4Cidr: '10.2.0.0/16' },
          status: { state: VirtualNetworkState.READY },
        },
        {
          id: 'vn-tenant-b',
          metadata: { name: 'default', tenant: 'tenant-b' },
          spec: { ipv4Cidr: '10.3.0.0/16' },
          status: { state: VirtualNetworkState.READY },
        },
        {
          id: 'vn-no-tenant',
          metadata: { name: 'legacy-network' },
          spec: { ipv4Cidr: '10.4.0.0/16' },
          status: { state: VirtualNetworkState.READY },
        },
      ] as VirtualNetwork[],
    });

    await screen.findAllByRole('link', { name: 'default' });
    const table = screen.getByRole('grid');
    const rows = within(table).getAllByRole('row');
    const tenantARow = rows.find((row) =>
      row.querySelector('a[href="/networking/virtual-networks/vn-tenant-a"]'),
    );
    const tenantBRow = rows.find((row) =>
      row.querySelector('a[href="/networking/virtual-networks/vn-tenant-b"]'),
    );
    const missingTenantRow = rows.find((row) =>
      within(row).queryByRole('link', { name: 'legacy-network' }),
    );

    expect(tenantARow).toBeDefined();
    expect(tenantBRow).toBeDefined();
    expect(missingTenantRow).toBeDefined();
    expect(getTableCellByLabel(tenantARow as HTMLElement, 'Tenant')).toHaveTextContent('tenant-a');
    expect(getTableCellByLabel(tenantBRow as HTMLElement, 'Tenant')).toHaveTextContent('tenant-b');
    expect(getTableCellByLabel(missingTenantRow as HTMLElement, 'Tenant')).toHaveTextContent('—');
  });

  it('offers only View details in the action menu', async () => {
    const { user } = renderPage();
    await screen.findByRole('link', { name: 'vn-prod' });

    await user.click(screen.getByRole('button', { name: 'Actions for vn-prod' }));

    expect(screen.getAllByRole('menuitem')).toHaveLength(1);
    expect(screen.getByRole('menuitem', { name: 'View details' })).toBeInTheDocument();
  });

  it('shows an empty state when no virtual networks exist', async () => {
    renderPage({ virtualNetworks: [] });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No virtual networks found', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('No virtual networks are available yet.')).toBeInTheDocument();
  });

  it('shows a filter-specific empty state when the search matches nothing', async () => {
    renderPage({ virtualNetworks: [] }, ['/?search=no-such-vn']);

    await waitFor(() => {
      expect(
        screen.getByRole('heading', {
          name: 'No virtual networks match your filters',
          level: 2,
        }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('Try a different state or search term.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('renders the state filter toggle', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'State' })).toBeInTheDocument();
    });
  });

  it('renders the list and card view switcher', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Card view' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'List view' })).toBeInTheDocument();
    });
  });

  it('shows the NAT gateway name and address, or a dash when none is attached', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage();

    expect(await screen.findByText('nat-egress')).toBeInTheDocument();
    expect(screen.getByText('203.0.113.10')).toBeInTheDocument();
    const table = screen.getByRole('grid');
    const rows = within(table).getAllByRole('row');
    const prodRow = rows.find((row) => within(row).queryByRole('link', { name: 'vn-prod' }));
    const devRow = rows.find((row) => within(row).queryByRole('link', { name: 'vn-dev' }));
    expect(prodRow).toBeDefined();
    expect(devRow).toBeDefined();

    const prodNatCell = getTableCellByLabel(prodRow as HTMLElement, 'NAT gateway');
    expect(within(prodNatCell).getByText('nat-egress')).toBeInTheDocument();
    expect(within(prodNatCell).getByText('203.0.113.10')).toBeInTheDocument();
    expect(within(prodNatCell).queryByText('Ready')).not.toBeInTheDocument();
    const devNatCell = getTableCellByLabel(devRow as HTMLElement, 'NAT gateway');
    expect(devNatCell).toHaveTextContent('—');
  });

  it('shows subnet and security group counts in the table', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage();

    await screen.findByRole('link', { name: 'vn-prod' });
    const table = screen.getByRole('grid');
    const prodRow = within(table)
      .getAllByRole('row')
      .find((row) => within(row).queryByRole('link', { name: 'vn-prod' }));
    expect(prodRow).toBeDefined();

    await waitFor(() => {
      expect(getTableCellByLabel(prodRow as HTMLElement, 'Subnets')).toHaveTextContent('1');
    });
    expect(getTableCellByLabel(prodRow as HTMLElement, 'Security groups')).toHaveTextContent('1');
  });

  it('shows unavailable subnet and security group counts when list requests fail', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage({
      onSubnetList: () => {
        throw new ConnectError('subnets unavailable', Code.Unavailable);
      },
      onSecurityGroupList: () => {
        throw new ConnectError('security groups unavailable', Code.Unavailable);
      },
    });

    await screen.findByRole('link', { name: 'vn-prod' });
    const table = screen.getByRole('grid');
    const prodRow = within(table)
      .getAllByRole('row')
      .find((row) => within(row).queryByRole('link', { name: 'vn-prod' }));
    expect(prodRow).toBeDefined();

    const prodRowElement = prodRow as HTMLElement;

    await waitFor(() => {
      expect(
        within(prodRowElement).getByRole('button', { name: 'Failed to load subnets' }),
      ).toBeInTheDocument();
      expect(
        within(prodRowElement).getByRole('button', { name: 'Failed to load security groups' }),
      ).toBeInTheDocument();
    });

    const subnetsCell = getTableCellByLabel(prodRowElement, 'Subnets');
    const securityGroupsCell = getTableCellByLabel(prodRowElement, 'Security groups');
    expect(within(subnetsCell).queryByText('0')).not.toBeInTheDocument();
    expect(within(securityGroupsCell).queryByText('0')).not.toBeInTheDocument();
  });

  it('fetches NAT gateways once for the table', async () => {
    let listCalls = 0;
    renderPage({
      onNatGatewayList: () => {
        listCalls += 1;
      },
    });

    await screen.findByRole('link', { name: 'vn-prod' });
    await waitFor(() => {
      expect(listCalls).toBe(1);
    });
  });
});
