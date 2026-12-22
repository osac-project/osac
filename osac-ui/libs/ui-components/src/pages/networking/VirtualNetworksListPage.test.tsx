import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import type {
  ExternalIP,
  NATGateway,
  Project,
  SecurityGroup,
  Subnet,
  VirtualNetwork,
} from '@osac/types';
import {
  ExternalIPState,
  NATGatewayState,
  SecurityGroupState,
  SubnetState,
  VirtualNetworkState,
} from '@osac/types';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';

import { VirtualNetworksListPage } from './VirtualNetworksListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const projects = [
  { id: 'project-1', metadata: { name: 'ml-project', tenant: 'test-tenant' } },
] as Project[];

const virtualNetworks = [
  {
    id: 'vn-1',
    metadata: {
      name: 'vn-prod',
      project: 'ml-project',
      tenant: 'test-tenant',
      creationTimestamp: { seconds: 1750000000n, nanos: 0 },
    },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
  },
  {
    id: 'vn-2',
    metadata: {
      name: 'vn-dev',
      project: 'dev-project',
      tenant: 'test-tenant',
      creationTimestamp: { seconds: 1750000000n, nanos: 0 },
    },
    spec: { ipv4Cidr: '10.1.0.0/16' },
    status: { state: VirtualNetworkState.PENDING },
  },
] as VirtualNetwork[];

const defaultVirtualNetwork = {
  id: 'vn-default',
  metadata: {
    name: 'default',
    project: 'ml-project',
    tenant: 'test-tenant',
    labels: { 'osac.openshift.io/default': 'true' },
  },
  spec: { ipv4Cidr: '10.9.0.0/16' },
  status: { state: VirtualNetworkState.READY },
} as unknown as VirtualNetwork;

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
    status: { state: NATGatewayState.NAT_GATEWAY_STATE_READY },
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
      projects,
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

const findRow = (name: string) => {
  const table = screen.getByRole('grid');
  const row = within(table)
    .getAllByRole('row')
    .find((candidate) => within(candidate).queryByRole('link', { name }));
  expect(row).toBeDefined();
  return row as HTMLElement;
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

  it('offers View details and Delete in the action menu', async () => {
    const { user } = renderPage();
    await screen.findByRole('link', { name: 'vn-prod' });

    await user.click(screen.getByRole('button', { name: 'Actions for vn-prod' }));

    expect(screen.getAllByRole('menuitem')).toHaveLength(2);
    expect(screen.getByRole('menuitem', { name: 'View details' })).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: /Delete/ })).toBeInTheDocument();
  });

  it('disables Delete with the loaded dependents', async () => {
    const { user } = renderPage();
    await screen.findByRole('link', { name: 'vn-prod' });

    await user.click(screen.getByRole('button', { name: 'Actions for vn-prod' }));

    expect(
      screen.getByText(
        'Delete is unavailable while this virtual network has a NAT gateway, subnet, or security groups.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('menuitem', { name: /Delete/ })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });

  it('deletes a virtual network without dependents after confirmation', async () => {
    const { user } = renderPage();
    await screen.findByRole('link', { name: 'vn-dev' });

    await user.click(screen.getByRole('button', { name: 'Actions for vn-dev' }));
    await user.click(screen.getByRole('menuitem', { name: /Delete/ }));

    expect(await screen.findByRole('heading', { name: /Delete vn-dev\?/ })).toBeInTheDocument();
  });

  it('shows a System managed badge next to the name and disables Delete on the default network', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    const { user } = renderPage({ virtualNetworks: [defaultVirtualNetwork] });

    expect(await screen.findByText('System managed')).toBeInTheDocument();

    // The badge sits in the name cell, next to the network link.
    const nameCell = getTableCellByLabel(findRow('default'), 'Name');
    expect(within(nameCell).getByRole('link', { name: 'default' })).toBeInTheDocument();
    expect(within(nameCell).getByText('System managed')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Actions for default' }));
    expect(screen.getByRole('menuitem', { name: /Delete/ })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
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
    expect(screen.getByText('Try a different project, state, or search term.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('renders the project and state filters', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Project' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'State' })).toBeInTheDocument();
    });
  });

  it('filters by project', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage(undefined, ['/?project=ml-project']);

    expect(await screen.findByRole('link', { name: 'vn-prod' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'vn-dev' })).not.toBeInTheDocument();
  });

  it('searches by CIDR', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage(undefined, ['/?search=10.1.0.0']);

    expect(await screen.findByRole('link', { name: 'vn-dev' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'vn-prod' })).not.toBeInTheDocument();
  });

  it('renders the list and card view switcher', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Card view' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'List view' })).toBeInTheDocument();
    });
  });

  it('shows the NAT gateway name and status, with the address in the popover', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    const { user } = renderPage();

    expect(await screen.findByText('nat-egress')).toBeInTheDocument();

    const prodNatCell = getTableCellByLabel(findRow('vn-prod'), 'NAT gateway');
    expect(within(prodNatCell).getByText('nat-egress')).toBeInTheDocument();
    expect(within(prodNatCell).getByText('Ready')).toBeInTheDocument();
    expect(within(prodNatCell).queryByText('203.0.113.10')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'View NAT gateway nat-egress' }));
    expect(await screen.findByText('203.0.113.10')).toBeInTheDocument();

    const devNatCell = getTableCellByLabel(findRow('vn-dev'), 'NAT gateway');
    expect(devNatCell).toHaveTextContent('—');
  });

  it('links the subnet and security group counters to the filtered lists', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage();

    await screen.findByRole('link', { name: 'vn-prod' });
    const prodRow = findRow('vn-prod');

    await waitFor(() => {
      expect(
        within(getTableCellByLabel(prodRow, 'Subnets')).getByRole('link', {
          name: 'View subnets for vn-prod',
        }),
      ).toHaveAttribute('href', '/networking/subnets?virtualNetwork=vn-1');
    });
    expect(
      within(getTableCellByLabel(prodRow, 'Security groups')).getByRole('link', {
        name: 'View security groups for vn-prod',
      }),
    ).toHaveAttribute('href', '/networking/security-groups?virtualNetwork=vn-1');
  });

  it('shows the project and when the network was created', async () => {
    localStorage.setItem(getViewTypePrefKey('virtual-networks'), 'list');
    renderPage();

    await screen.findByRole('link', { name: 'vn-prod' });
    const prodRow = findRow('vn-prod');

    expect(getTableCellByLabel(prodRow, 'Project')).toHaveTextContent('ml-project');
    expect(getTableCellByLabel(prodRow, 'Created').querySelector('time')).not.toBeNull();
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
    const prodRowElement = findRow('vn-prod');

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
