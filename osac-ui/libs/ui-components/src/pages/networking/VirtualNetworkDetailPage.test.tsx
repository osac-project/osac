import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import type {
  ExternalIP,
  NATGateway,
  Project,
  SecurityGroup,
  Subnet,
  VirtualNetwork,
  VirtualNetworksDeleteRequest,
} from '@osac/types';
import {
  ExternalIPState,
  NATGatewayState,
  NATGatewayStatusSchema,
  Protocol,
  SecurityGroupState,
  SubnetState,
  VirtualNetworkLocalReferenceSchema,
  VirtualNetworkState,
  VirtualNetworksDeleteResponseSchema,
} from '@osac/types';

import AttachNatGatewayWizardPage from './AttachNatGatewayWizardPage';
import { VirtualNetworkDetailPage } from './VirtualNetworkDetailPage';
import type {
  MockApiFixtures,
  MockTransportOverrides,
} from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const mockVN = {
  id: 'vn-1',
  metadata: {
    name: 'vn-prod',
    project: 'ml-project',
    tenant: 'test-tenant',
    creationTimestamp: { seconds: 1750000000n, nanos: 0 },
  },
  spec: { ipv4Cidr: '10.0.0.0/16' },
  status: { state: VirtualNetworkState.READY },
} as VirtualNetwork;

const mockProjects = [
  { id: 'project-1', metadata: { name: 'ml-project', tenant: 'test-tenant' } },
] as Project[];

const mockSubnets = [
  {
    id: 'subnet-1',
    metadata: { name: 'subnet-a' },
    spec: { ipv4Cidr: '10.0.1.0/24', virtualNetwork: { id: 'vn-1' } },
    status: { state: SubnetState.READY },
  },
] as Subnet[];

const mockSecurityGroups: SecurityGroup[] = [
  {
    $typeName: 'osac.public.v1.SecurityGroup',
    id: 'sg-1',
    metadata: {
      $typeName: 'osac.public.v1.Metadata',
      name: 'sg-web',
      annotations: {},
      creator: 'foo',
      labels: {},
      project: 'foo',
      tenant: 'foo',
      version: 1,
    },
    spec: {
      $typeName: 'osac.public.v1.SecurityGroupSpec',
      virtualNetwork: create(VirtualNetworkLocalReferenceSchema, { id: 'vn-1' }),
      ingress: [
        {
          $typeName: 'osac.public.v1.SecurityRule',
          protocol: Protocol.TCP,
          portFrom: 80,
          portTo: 80,
        },
      ],
      egress: [],
    },
    status: {
      $typeName: 'osac.public.v1.SecurityGroupStatus',
      state: SecurityGroupState.READY,
    },
  },
];

const attachedNat = {
  id: 'nat-1',
  metadata: { name: 'nat-egress' },
  spec: { virtualNetwork: { id: 'vn-1' }, externalIp: { id: 'eip-1' } },
  status: { state: NATGatewayState.NAT_GATEWAY_STATE_READY },
} as NATGateway;

const attachedIp = {
  id: 'eip-1',
  metadata: { name: 'eip-1' },
  status: {
    state: ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED,
    attached: false,
    address: '203.0.113.10',
  },
} as ExternalIP;

const noDependents: MockApiFixtures = {
  subnets: [],
  securityGroups: [],
  natGateways: [],
};

const renderPage = (
  fixtures: MockApiFixtures = {},
  transportOverrides: MockTransportOverrides = {},
) =>
  renderWithProviders(
    <Routes>
      <Route
        path="/networking/virtual-networks/:id/nat-gateway/attach"
        element={<AttachNatGatewayWizardPage />}
      />
      <Route path="/networking/virtual-networks" element={<div>virtual networks list</div>} />
      <Route path="/projects/:id" element={<div>project details</div>} />
      <Route path="/networking/virtual-networks/:id" element={<VirtualNetworkDetailPage />} />
    </Routes>,
    {
      routerEntries: ['/networking/virtual-networks/vn-1'],
      apiFixtures: {
        projects: mockProjects,
        virtualNetworks: [mockVN],
        subnets: mockSubnets,
        securityGroups: mockSecurityGroups,
        ...fixtures,
      },
      transportOverrides,
    },
  );

const openActions = async (user: { click: (element: Element) => Promise<void> }) => {
  await user.click(await screen.findByRole('button', { name: 'Actions' }));
};

const openDeleteConfirmation = async (user: { click: (element: Element) => Promise<void> }) => {
  await openActions(user);
  await user.click(screen.getByRole('menuitem', { name: /^Delete/ }));
};

describe('VirtualNetworkDetailPage', () => {
  it('renders the overview, configuration and inventory columns', async () => {
    renderPage();

    expect(await screen.findByRole('heading', { name: 'Overview' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Configuration' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Inventory' })).toBeInTheDocument();
    expect(screen.getByText('10.0.0.0/16')).toBeInTheDocument();
  });

  it('links the project and shows when the network was created', async () => {
    renderPage();

    expect(await screen.findByRole('link', { name: 'ml-project' })).toHaveAttribute(
      'href',
      '/projects/project-1',
    );
    expect(screen.getByText('Created')).toBeInTheDocument();
    expect(document.querySelector('time')).not.toBeNull();
  });

  it('links the subnet and security group counters to the filtered lists', async () => {
    renderPage();

    expect(await screen.findByRole('link', { name: 'View subnets for vn-prod' })).toHaveAttribute(
      'href',
      '/networking/subnets?virtualNetwork=vn-1',
    );
    expect(screen.getByRole('link', { name: 'View security groups for vn-prod' })).toHaveAttribute(
      'href',
      '/networking/security-groups?virtualNetwork=vn-1',
    );
  });

  it('shows a system-managed badge and an explanation for the default network', async () => {
    renderPage({
      virtualNetworks: [
        {
          ...mockVN,
          metadata: {
            ...mockVN.metadata,
            labels: { 'osac.openshift.io/default': 'true' },
          },
        } as VirtualNetwork,
      ],
    });

    expect(await screen.findByText('System managed')).toBeInTheDocument();
    expect(screen.getByText('Tenant default network')).toBeInTheDocument();
    expect(
      screen.getByText('This virtual network is automatically created and managed by the system.'),
    ).toBeInTheDocument();
  });

  it('shows the provisioning failure message', async () => {
    renderPage({
      virtualNetworks: [
        {
          ...mockVN,
          status: {
            state: VirtualNetworkState.FAILED,
            message: 'cudn_evpn create_virtual_network: namespace exists',
          },
        } as VirtualNetwork,
      ],
    });

    expect(await screen.findByText('Provisioning failed')).toBeInTheDocument();
    expect(screen.getByText(/namespace exists/)).toBeInTheDocument();
  });

  it('offers Create NAT gateway when none is attached and opens the attach wizard', async () => {
    const { user } = renderPage({ natGateways: [] });

    const createButton = await screen.findByRole('button', { name: 'Create NAT gateway' });
    await user.click(createButton);

    expect(screen.getByRole('heading', { name: 'NAT gateway attachment' })).toBeInTheDocument();
  });

  it('shows the NAT gateway name, status and address when attached', async () => {
    renderPage({ natGateways: [attachedNat], externalIps: [attachedIp] });

    expect(await screen.findByText('nat-egress')).toBeInTheDocument();
    expect(screen.getByText('203.0.113.10')).toBeInTheDocument();
    expect(screen.getAllByText('Ready').length).toBeGreaterThan(0);
  });

  it('detaches the NAT gateway after confirmation', async () => {
    const { user } = renderPage({ natGateways: [attachedNat], externalIps: [attachedIp] });

    await user.click(await screen.findByRole('button', { name: 'Detach' }));

    expect(await screen.findByRole('heading', { name: /Delete nat-egress\?/ })).toBeInTheDocument();
  });

  it('disables Detach while the NAT gateway is deleting', async () => {
    const { user } = renderPage({
      natGateways: [
        {
          ...attachedNat,
          status: create(NATGatewayStatusSchema, {
            state: NATGatewayState.NAT_GATEWAY_STATE_DELETING,
          }),
        },
      ],
      externalIps: [attachedIp],
    });

    const detach = await screen.findByRole('button', { name: 'Detach' });
    expect(detach).toHaveAttribute('aria-disabled', 'true');

    await user.click(detach);
    expect(screen.queryByRole('heading', { name: /Delete nat-egress\?/ })).not.toBeInTheDocument();
  });

  it('disables Detach for a default NAT gateway', async () => {
    renderPage({
      natGateways: [
        {
          ...attachedNat,
          metadata: {
            ...attachedNat.metadata,
            labels: { 'osac.openshift.io/default': 'true' },
          },
        } as NATGateway,
      ],
      externalIps: [attachedIp],
    });

    expect(await screen.findByRole('button', { name: 'Detach' })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });

  describe('delete', () => {
    it('disables Delete with the loaded dependents', async () => {
      const { user } = renderPage({ natGateways: [] });

      await openActions(user);

      expect(
        screen.getByText(
          'Delete is unavailable while this virtual network has a NAT gateway, subnet, or security groups.',
        ),
      ).toBeInTheDocument();
      expect(screen.getByRole('menuitem', { name: /^Delete/ })).toHaveAttribute(
        'aria-disabled',
        'true',
      );
    });

    it('deletes the virtual network and returns to the list', async () => {
      let deleteRequest: VirtualNetworksDeleteRequest | undefined;
      const { user } = renderPage(noDependents, {
        onVirtualNetworkDelete: (req) => {
          deleteRequest = req;
          return create(VirtualNetworksDeleteResponseSchema);
        },
      });

      await screen.findByRole('heading', { name: 'vn-prod' });
      await openDeleteConfirmation(user);
      expect(screen.getByRole('heading', { name: /Delete vn-prod\?/ })).toBeInTheDocument();
      expect(screen.getByText(/Remove all dependent resources first/)).toBeInTheDocument();

      await user.click(
        within(screen.getByRole('dialog')).getByRole('button', { name: /^Delete$/ }),
      );

      await waitFor(() => expect(deleteRequest?.id).toBe('vn-1'));
      expect(await screen.findByText('virtual networks list')).toBeInTheDocument();
    });

    it('keeps the modal open and shows the server error when deletion fails', async () => {
      const { user } = renderPage(noDependents, {
        onVirtualNetworkDelete: () => {
          throw new ConnectError(
            'cannot delete virtual network: referenced by Subnet subnet-1',
            Code.FailedPrecondition,
          );
        },
      });

      await screen.findByRole('heading', { name: 'vn-prod' });
      await openDeleteConfirmation(user);
      await user.click(
        within(screen.getByRole('dialog')).getByRole('button', { name: /^Delete$/ }),
      );

      expect(await screen.findByText('Failed to delete virtual network')).toBeInTheDocument();
      expect(screen.getByText(/referenced by Subnet subnet-1/)).toBeInTheDocument();
      expect(screen.getByRole('heading', { name: /Delete vn-prod\?/ })).toBeInTheDocument();
    });

    it('does not delete when Cancel is clicked', async () => {
      const onVirtualNetworkDelete = vi.fn();
      const { user } = renderPage(noDependents, { onVirtualNetworkDelete });

      await screen.findByRole('heading', { name: 'vn-prod' });
      await openDeleteConfirmation(user);
      await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: /Cancel/ }));

      expect(onVirtualNetworkDelete).not.toHaveBeenCalled();
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });

    it('disables Delete until the virtual network is loaded', async () => {
      let resolveVnGet: ((value: { object?: VirtualNetwork }) => void) | undefined;
      const pendingVnGet = new Promise<{ object?: VirtualNetwork }>((resolve) => {
        resolveVnGet = resolve;
      });

      const { user } = renderPage({}, { onVirtualNetworkGet: () => pendingVnGet });

      await openActions(user);
      expect(screen.getByRole('menuitem', { name: /^Delete/ })).toHaveAttribute(
        'aria-disabled',
        'true',
      );

      resolveVnGet?.({ object: mockVN });
      await screen.findByRole('heading', { name: 'vn-prod' });
    });

    it('disables Delete for a default virtual network', async () => {
      const { user } = renderPage({
        virtualNetworks: [
          {
            ...mockVN,
            metadata: {
              ...mockVN.metadata,
              labels: { 'osac.openshift.io/default': 'true' },
            },
          } as VirtualNetwork,
        ],
      });

      await screen.findByRole('heading', { name: /vn-prod/ });
      await openActions(user);

      expect(screen.getAllByText('System managed').length).toBeGreaterThan(0);
      expect(screen.getByRole('menuitem', { name: /^Delete/ })).toHaveAttribute(
        'aria-disabled',
        'true',
      );
    });
  });
});
