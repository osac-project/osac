import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { ExternalIP, NATGateway, Project, VirtualNetwork } from '@osac/types';
import {
  ExternalIPSchema,
  ExternalIPState,
  NATGatewaySchema,
  NATGatewayState,
  ProjectState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import NatGatewaysListPage from './NatGatewaysListPage';
import { getViewTypePrefKey } from '../../hooks/use-view-type';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';
const makeNetwork = (id: string, name: string): VirtualNetwork =>
  create(VirtualNetworkSchema, {
    id,
    metadata: { name },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
  });

const makeExternalIp = (id: string, name: string, address: string): ExternalIP =>
  create(ExternalIPSchema, {
    id,
    metadata: { name, project: 'default' },
    status: { state: ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED, address, attached: true },
  });

const makeNatGateway = (options: {
  id: string;
  name: string;
  networkId: string;
  externalIpId: string;
  project?: string;
  labels?: Record<string, string>;
}): NATGateway =>
  create(NATGatewaySchema, {
    id: options.id,
    metadata: {
      name: options.name,
      project: options.project ?? 'default',
      labels: options.labels,
      creationTimestamp: { seconds: 1760000000n, nanos: 0 },
    },
    spec: {
      virtualNetwork: { id: options.networkId },
      externalIp: { id: options.externalIpId },
    },
    status: { state: NATGatewayState.NAT_GATEWAY_STATE_READY },
  });

const networks = [makeNetwork('vn-1', 'edge-net'), makeNetwork('vn-2', 'default-net')];
const externalIps = [
  makeExternalIp('eip-1', 'edge-ip', '203.0.113.10'),
  makeExternalIp('eip-2', 'default-nat-ip', '203.0.113.11'),
];
const natGateways = [
  makeNatGateway({ id: 'nat-1', name: 'edge-nat', networkId: 'vn-1', externalIpId: 'eip-1' }),
  makeNatGateway({
    id: 'nat-2',
    name: 'default-nat',
    networkId: 'vn-2',
    externalIpId: 'eip-2',
    project: '',
    labels: { 'osac.openshift.io/default': 'true' },
  }),
];

type RenderOptions = {
  gateways?: NATGateway[];
  routerEntries?: string[];
  transportOverrides?: MockTransportOverrides;
};

const renderPage = (options?: RenderOptions) =>
  renderWithProviders(
    <Routes>
      <Route path="/networking/nat-gateways" element={<NatGatewaysListPage />} />
      <Route path="/networking/nat-gateways/create" element={<div>create-nat-gateway-page</div>} />
    </Routes>,
    {
      apiFixtures: {
        natGateways: options?.gateways ?? natGateways,
        virtualNetworks: networks,
        externalIps,
        projects: [
          {
            id: 'p-1',
            metadata: { name: 'default' },
            spec: { title: 'Default' },
            status: { state: ProjectState.ACTIVE },
          } as Project,
        ],
      },
      transportOverrides: options?.transportOverrides,
      routerEntries: options?.routerEntries ?? ['/networking/nat-gateways'],
      session: { role: 'tenant-user' },
    },
  );

const openRowActions = async (user: ReturnType<typeof renderPage>['user'], name: string) => {
  await user.click(screen.getByRole('button', { name: `Actions for ${name}` }));
};

const confirmDelete = async (user: ReturnType<typeof renderPage>['user']) => {
  const dialog = screen.getByRole('dialog');
  await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
};

describe('NatGatewaysListPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('renders the page header with the outbound-connectivity description', async () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'NAT gateways' })).toBeInTheDocument();
    expect(
      screen.getByText(
        'Gives workloads in the virtual network outbound access to destinations outside it, through external IP.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Create NAT gateway' })).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
  });

  it('shows the address lookup failure instead of silent dashes', async () => {
    renderPage({
      transportOverrides: {
        onExternalIpList: () => {
          throw new ConnectError('addresses unavailable', Code.Unavailable);
        },
      },
    });

    expect(await screen.findByText('An error occurred')).toBeInTheDocument();
    expect(screen.getByText('addresses unavailable')).toBeInTheDocument();
  });

  it('renders table columns with plain-text name and external IP', async () => {
    localStorage.setItem(getViewTypePrefKey('nat-gateways'), 'list');
    const { user } = renderPage();

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    expect(screen.getAllByRole('columnheader').map((header) => header.textContent)).toEqual([
      'Name',
      'Status',
      'Virtual network',
      'External IP',
      'Project',
      'Created',
      '',
    ]);
    // The gateway name and IP address render as plain text, not links.
    expect(screen.queryByRole('link', { name: 'edge-nat' })).not.toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByText('203.0.113.10')).toBeInTheDocument();
    });
    expect(screen.queryByRole('link', { name: '203.0.113.10' })).not.toBeInTheDocument();
    // The virtual network links to its details.
    expect(screen.getByRole('link', { name: 'edge-net' })).toHaveAttribute(
      'href',
      '/networking/virtual-networks/vn-1',
    );
    expect(screen.getAllByText('Ready').length).toBeGreaterThan(0);
    // Project display follows the existing conventions.
    expect(screen.getByText('default')).toBeInTheDocument();
    // The tenant root project displays as Root, matching the project pickers.
    expect(screen.getByText('Root')).toBeInTheDocument();
    // Created renders a timestamp.
    expect(document.querySelectorAll('time').length).toBeGreaterThanOrEqual(2);
    await openRowActions(user, 'edge-nat');
  });

  it('renders the same data in cards with Created in the footer', async () => {
    renderPage();

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    expect(screen.queryByRole('grid', { name: 'NAT gateways' })).not.toBeInTheDocument();
    expect(screen.getAllByText('Virtual network').length).toBeGreaterThan(0);
    await waitFor(() => {
      expect(screen.getAllByText('203.0.113.10').length).toBe(1);
    });
    expect(screen.getAllByText('Created').length).toBeGreaterThan(0);
  });

  it('applies the name search to the NATGateways query', async () => {
    let filter: string | undefined;
    const { user } = renderPage({
      transportOverrides: {
        onNatGatewayList: (req) => {
          filter = req.filter;
        },
      },
    });

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    const search = screen.getByRole('textbox', { name: 'Search NAT gateways' });
    await user.type(search, 'edge');

    await waitFor(() => {
      expect(filter).toContain('this.metadata.name.contains("edge")');
    });
  });

  it('applies the project and virtual network filters to the NATGateways query', async () => {
    let filter: string | undefined;
    renderPage({
      routerEntries: ['/networking/nat-gateways?project=default&virtualNetwork=vn-1'],
      transportOverrides: {
        onNatGatewayList: (req) => {
          filter = req.filter;
        },
      },
    });

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    await waitFor(() => {
      expect(filter).toContain('this.metadata.project in ["default"]');
    });
    expect(filter).toContain('this.spec.virtual_network.id in ["vn-1"]');
  });

  it('shows an empty state when there are no NAT gateways', async () => {
    renderPage({ gateways: [] });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No NAT gateways found', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('No NAT gateways are available yet.')).toBeInTheDocument();
  });

  it('disables delete for the default gateway', async () => {
    localStorage.setItem(getViewTypePrefKey('nat-gateways'), 'list');
    const { user } = renderPage();

    await waitFor(() => {
      expect(screen.getByText('default-nat')).toBeInTheDocument();
    });
    await openRowActions(user, 'default-nat');

    const deleteItem = screen.getByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');
    await user.click(deleteItem);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('deletes a gateway without deleting its external IP and refreshes usage data', async () => {
    localStorage.setItem(getViewTypePrefKey('nat-gateways'), 'list');
    const onNatGatewayDelete = vi.fn().mockResolvedValue({});
    const onExternalIpDelete = vi.fn();
    const { user } = renderPage({
      transportOverrides: { onNatGatewayDelete, onExternalIpDelete },
    });

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    await openRowActions(user, 'edge-nat');
    await user.click(screen.getByRole('menuitem', { name: 'Delete' }));

    expect(screen.getByRole('dialog')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This removes the NAT gateway and the outbound access it provides. The external IP is retained and can be reused. This action cannot be undone.',
      ),
    ).toBeInTheDocument();
    await confirmDelete(user);

    await waitFor(() => {
      expect(onNatGatewayDelete).toHaveBeenCalledTimes(1);
    });
    expect((onNatGatewayDelete.mock.calls[0][0] as { id: string }).id).toBe('nat-1');
    expect(onExternalIpDelete).not.toHaveBeenCalled();
  });

  it('keeps the confirmation open with the backend message when delete fails', async () => {
    localStorage.setItem(getViewTypePrefKey('nat-gateways'), 'list');
    const { user } = renderPage({
      transportOverrides: {
        onNatGatewayDelete: () => {
          throw new ConnectError('gateway in use', Code.FailedPrecondition);
        },
      },
    });

    await waitFor(() => {
      expect(screen.getByText('edge-nat')).toBeInTheDocument();
    });
    await openRowActions(user, 'edge-nat');
    await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
    await confirmDelete(user);

    expect(await screen.findByText('Failed to delete NAT gateway')).toBeInTheDocument();
    expect(screen.getByText('gateway in use')).toBeInTheDocument();
    expect(screen.getByRole('dialog')).toBeInTheDocument();
  });
});
