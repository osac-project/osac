import { Route, Routes, useSearchParams } from 'react-router-dom';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import type { SecurityGroup, VirtualNetwork } from '@osac/types';
import { Protocol, SecurityGroupState, VirtualNetworkState } from '@osac/types';
import { buildNetworkingListFilter } from '@osac/ui-components/components/networking/virtual-network-list-utils';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';

import { SecurityGroupsListPage } from './SecurityGroupsListPage';
import { renderWithProviders } from '../../test-utils/TestProviders';

const mockVirtualNetworks = [
  {
    id: 'vn-1',
    metadata: { name: 'vn-prod' },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
  },
] as VirtualNetwork[];

const mockSecurityGroups = [
  {
    id: 'sg-1',
    metadata: { name: 'sg-web' },
    spec: {
      virtualNetwork: { id: 'vn-1' },
      ingress: [{ protocol: Protocol.TCP, portFrom: 80, portTo: 80 }],
      egress: [],
    },
    status: { state: SecurityGroupState.READY },
  },
  {
    id: 'sg-2',
    metadata: { name: 'sg-db' },
    spec: {
      virtualNetwork: { id: 'vn-1' },
      ingress: [{ protocol: Protocol.TCP, portFrom: 3306, portTo: 3306 }],
      egress: [{ protocol: Protocol.ALL }],
    },
    status: { state: SecurityGroupState.PENDING },
  },
] as SecurityGroup[];

type RenderOptions = {
  securityGroups?: SecurityGroup[];
  virtualNetworks?: VirtualNetwork[];
  onSecurityGroupList?: (req: unknown) => void;
  routerEntries?: string[];
};

const CreateSecurityGroupProbe = () => {
  const [searchParams] = useSearchParams();
  return <div>{`create-security-group-page:${searchParams.get('virtualNetwork') ?? ''}`}</div>;
};

const renderPage = (options?: RenderOptions) =>
  renderWithProviders(
    <Routes>
      <Route path="/networking/security-groups" element={<SecurityGroupsListPage />} />
      <Route path="/networking/security-groups/create" element={<CreateSecurityGroupProbe />} />
      <Route path="/" element={<SecurityGroupsListPage />} />
    </Routes>,
    {
      apiFixtures: {
        virtualNetworks: options?.virtualNetworks ?? mockVirtualNetworks,
        securityGroups: options?.securityGroups ?? mockSecurityGroups,
      },
      transportOverrides: {
        onSecurityGroupList: options?.onSecurityGroupList,
      },
      routerEntries: options?.routerEntries ?? ['/networking/security-groups'],
    },
  );

const getTableCellByLabel = (row: HTMLElement, label: string) => {
  const cell = within(row)
    .getAllByRole('cell')
    .find((c) => c.getAttribute('data-label') === label);
  expect(cell).toBeDefined();
  return cell as HTMLElement;
};

describe('SecurityGroupsListPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('renders page title, description, and create button', async () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Security groups' })).toBeInTheDocument();
    expect(
      screen.getByText('Manage firewall rules for your virtual networks.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create security group' })).toBeInTheDocument();
    await screen.findByRole('link', { name: 'sg-web' });
  });

  it('renders the list and card view switcher', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Card view' })).toBeInTheDocument();
      expect(screen.getByRole('button', { name: 'List view' })).toBeInTheDocument();
    });
  });

  it('renders security groups as cards by default', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'sg-web' })).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'sg-db' })).toBeInTheDocument();
    });
    expect(screen.getAllByText('Project').length).toBeGreaterThanOrEqual(1);
    expect(screen.getAllByText('Inbound Rules').length).toBeGreaterThanOrEqual(1);
    expect(screen.queryByRole('grid', { name: 'Security groups' })).not.toBeInTheDocument();
  });

  it('renders the project filter', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Project' })).toBeInTheDocument();
    });
  });

  it('renders table with Name, Status, Project, Virtual Network, rule, and Created columns in list view', async () => {
    localStorage.setItem(getViewTypePrefKey('security-groups'), 'list');
    renderPage();

    const table = await screen.findByRole('grid', { name: 'Security groups' });
    expect(within(table).getByText('Name')).toBeInTheDocument();
    expect(within(table).getByText('Status')).toBeInTheDocument();
    expect(within(table).getByText('Project')).toBeInTheDocument();
    expect(within(table).getByText('Virtual Network')).toBeInTheDocument();
    expect(within(table).getByText('Inbound Rules')).toBeInTheDocument();
    expect(within(table).getByText('Outbound Rules')).toBeInTheDocument();
    expect(within(table).getByText('Created')).toBeInTheDocument();
  });

  it('displays security groups with virtual network links and rule counts in list view', async () => {
    localStorage.setItem(getViewTypePrefKey('security-groups'), 'list');
    renderPage();

    await screen.findByRole('link', { name: 'sg-web' });
    const vnLinks = await waitFor(() => {
      const links = screen.getAllByRole('link', { name: 'vn-prod' });
      expect(links).toHaveLength(2);
      return links;
    });
    vnLinks.forEach((link) => {
      expect(link).toHaveAttribute('href', '/networking/virtual-networks/vn-1');
    });

    const table = screen.getByRole('grid', { name: 'Security groups' });
    const webRow = within(table)
      .getAllByRole('row')
      .find((row) => within(row).queryByRole('link', { name: 'sg-web' }));
    const dbRow = within(table)
      .getAllByRole('row')
      .find((row) => within(row).queryByRole('link', { name: 'sg-db' }));
    expect(webRow).toBeDefined();
    expect(dbRow).toBeDefined();

    expect(getTableCellByLabel(webRow as HTMLElement, 'Project')).toHaveTextContent('Root');
    expect(getTableCellByLabel(dbRow as HTMLElement, 'Project')).toHaveTextContent('Root');
    expect(getTableCellByLabel(webRow as HTMLElement, 'Inbound Rules')).toHaveTextContent('1');
    expect(getTableCellByLabel(webRow as HTMLElement, 'Outbound Rules')).toHaveTextContent('0');
    expect(getTableCellByLabel(dbRow as HTMLElement, 'Inbound Rules')).toHaveTextContent('1');
    expect(getTableCellByLabel(dbRow as HTMLElement, 'Outbound Rules')).toHaveTextContent('1');

    expect(within(table).getAllByRole('row')).toHaveLength(3);
  });

  it('shows an empty state when no security groups exist', async () => {
    renderPage({ securityGroups: [] });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No security groups found', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('No security groups are available yet.')).toBeInTheDocument();
  });

  it('shows a filter-specific empty state when the search matches nothing', async () => {
    renderPage({ securityGroups: [], routerEntries: ['/?search=no-such-sg'] });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', {
          name: 'No security groups match your filters',
          level: 2,
        }),
      ).toBeInTheDocument();
    });
    expect(
      screen.getByText('Try a different project, virtual network, or search term.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('sends a CEL filter when filtering security groups by search', async () => {
    let lastFilter: string | undefined;
    const { user } = renderPage({
      onSecurityGroupList: (req) => {
        lastFilter = (req as { filter?: string }).filter;
      },
    });

    await screen.findByRole('link', { name: 'sg-web' });

    const searchInput = screen.getByRole('textbox', { name: 'Search security groups' });
    await user.type(searchInput, 'web');

    await waitFor(() => {
      expect(lastFilter).toBe(buildNetworkingListFilter(undefined, 'web', []));
      expect(screen.queryByRole('link', { name: 'sg-db' })).not.toBeInTheDocument();
    });
    expect(screen.getByRole('link', { name: 'sg-web' })).toBeInTheDocument();
  });

  it('explains a disabled Delete for a system-managed row', async () => {
    const defaultGroup = {
      ...mockSecurityGroups[0],
      id: 'sg-default',
      metadata: { name: 'sg-default', labels: { 'osac.openshift.io/default': 'true' } },
    } as unknown as SecurityGroup;
    const { user } = renderPage({ securityGroups: [defaultGroup] });

    await screen.findByRole('link', { name: 'sg-default' });
    await user.click(screen.getByRole('button', { name: /Actions for sg-default/ }));

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteItem);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'The default security group cannot be deleted.',
    );
  });

  it('opens the create page when Create is clicked', async () => {
    const { user } = renderPage();

    await screen.findByRole('link', { name: 'sg-web' });
    await user.click(screen.getByRole('button', { name: 'Create security group' }));
    expect(screen.getByText('create-security-group-page:')).toBeInTheDocument();
  });

  it('renders the virtual network filter', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Virtual network' })).toBeInTheDocument();
    });
  });

  it('loads the network options when the filter is opened', async () => {
    const { user } = renderPage();

    await screen.findByRole('link', { name: 'sg-web' });
    expect(screen.queryByText('vn-prod (10.0.0.0/16)')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Virtual network' }));

    expect(await screen.findByText('vn-prod (10.0.0.0/16)')).toBeInTheDocument();
  });

  it('filters by the virtual network in the URL', async () => {
    const otherNetwork = {
      id: 'vn-2',
      metadata: { name: 'vn-dev' },
      spec: { ipv4Cidr: '10.1.0.0/16' },
      status: { state: VirtualNetworkState.READY },
    } as VirtualNetwork;
    const otherGroup = {
      id: 'sg-other',
      metadata: { name: 'sg-other' },
      spec: { virtualNetwork: { id: 'vn-2' }, ingress: [], egress: [] },
      status: { state: SecurityGroupState.READY },
    } as unknown as SecurityGroup;

    renderPage({
      virtualNetworks: [...mockVirtualNetworks, otherNetwork],
      securityGroups: [...mockSecurityGroups, otherGroup],
      routerEntries: ['/networking/security-groups?virtualNetwork=vn-2'],
    });

    expect(await screen.findByRole('link', { name: 'sg-other' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'sg-web' })).not.toBeInTheDocument();
    expect(screen.getByText('vn-dev (10.1.0.0/16)')).toBeInTheDocument();
  });

  it('prefills the create page with the selected virtual network', async () => {
    const { user } = renderPage({
      routerEntries: ['/networking/security-groups?virtualNetwork=vn-1'],
    });

    await screen.findByRole('link', { name: 'sg-web' });
    await user.click(screen.getByRole('button', { name: 'Create security group' }));
    expect(screen.getByText('create-security-group-page:vn-1')).toBeInTheDocument();
  });
});
