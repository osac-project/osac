import { type MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { NetworkClassSchema, NetworkClassState, Protocol } from '@osac/types/private';

import { NetworkClassPage } from './NetworkClassPage';
import { makeNetworkClass } from '../../test-utils/networkClassFixtures';
import { renderWithProviders } from '../../test-utils/TestProviders';

type NetworkClassInit = MessageInitShape<typeof NetworkClassSchema>;

const baseInit = {
  id: 'network-class-1',
  title: 'Red Hat OpenStack provider networking',
  description: 'Tenant networks are provided by the OpenStack fabric.',
  fabricManager: 'osp-fabric',
  k8sManager: 'cudn_evpn',
  status: {
    state: NetworkClassState.READY,
    networkType: 'evpn',
    networkManagers: {
      fabric: { name: 'osp-fabric', ansibleRole: 'osac_manager_osp_fabric' },
      kubernetes: { name: 'cudn_evpn', ansibleRole: 'osac_manager_cudn' },
    },
    securityGroupIcmp: true,
  },
  spec: {
    defaults: {
      virtualNetworkIpv4Cidr: '10.100.0.0/16',
      subnetIpv4Cidr: '10.100.0.0/20',
      ingressRules: [{ protocol: Protocol.ALL, ipv4Cidr: '10.100.0.0/16' }],
      egressRules: [{ protocol: Protocol.ALL, ipv4Cidr: '0.0.0.0/0' }],
    },
    eastWestCapabilities: { supportsEastWestEthernet: true },
    addressPlan: { overlay: 0.5, fabric: 0.25, lbVip: 0.25 },
  },
};

const renderPage = (inits: NetworkClassInit[] = [baseInit]) =>
  renderWithProviders(<NetworkClassPage />, {
    apiFixtures: { networkClasses: inits.map((init) => makeNetworkClass(init)) },
  });

describe('NetworkClassPage', () => {
  it('renders the page title and subtitle with no action buttons', async () => {
    renderPage();

    expect(await screen.findByRole('heading', { name: 'Network class' })).toBeInTheDocument();
    expect(
      screen.getByText('How this deployment provides tenant networking. Created by the installer.'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /create|edit|delete/i })).not.toBeInTheDocument();
  });

  it('renders the class card with the API title and description, not a generic heading', async () => {
    renderPage();

    expect(await screen.findByText('Red Hat OpenStack provider networking')).toBeInTheDocument();
    expect(
      screen.getByText('Tenant networks are provided by the OpenStack fabric.'),
    ).toBeInTheDocument();
    expect(screen.queryByText('Overview')).not.toBeInTheDocument();
  });

  it('renders status, network type, resolved managers, and capabilities', async () => {
    renderPage();

    expect(await screen.findByText('Ready')).toBeInTheDocument();
    expect(screen.getByText('evpn')).toBeInTheDocument();
    expect(screen.getAllByText('osp-fabric').length).toBeGreaterThan(0);
    expect(screen.getByText('osac_manager_osp_fabric')).toBeInTheDocument();
    expect(screen.getAllByText('cudn_evpn').length).toBeGreaterThan(0);
    expect(screen.getByText('osac_manager_cudn')).toBeInTheDocument();
    expect(screen.getByText('East-west Ethernet')).toBeInTheDocument();
    expect(screen.getByText('ICMP in security groups')).toBeInTheDocument();
  });

  it('shows a configured-but-unresolved manager with (not resolved yet)', async () => {
    renderPage([
      {
        ...baseInit,
        status: { state: NetworkClassState.PENDING, networkManagers: {} },
      },
    ]);

    // Both configured managers lack a resolution, and Pending is shown.
    expect(await screen.findAllByText('(not resolved yet)')).toHaveLength(2);
    expect(screen.getByText('Pending')).toBeInTheDocument();
  });

  it('shows None (virtual machines are disabled) without a Kubernetes manager', async () => {
    renderPage([{ ...baseInit, k8sManager: undefined }]);

    expect(await screen.findByText('None (virtual machines are disabled)')).toBeInTheDocument();
  });

  it('distinguishes the three ICMP states', async () => {
    const { unmount } = renderPage();
    // Supported appears for both East-west Ethernet and ICMP.
    expect((await screen.findAllByText('Supported')).length).toBeGreaterThan(1);

    unmount();
    const { unmount: unmountNotSupported } = renderPage([
      {
        ...baseInit,
        status: { ...baseInit.status, securityGroupIcmp: false },
      },
    ]);
    expect(await screen.findByText('Not supported')).toBeInTheDocument();
    expect(
      screen.getByText(
        'A network manager does not support ICMP rules, so security groups reject them. The All protocol still includes ICMP.',
      ),
    ).toBeInTheDocument();

    unmountNotSupported();
    renderPage([
      {
        ...baseInit,
        status: {
          state: NetworkClassState.READY,
          networkType: 'evpn',
          networkManagers: baseInit.status?.networkManagers,
        },
      },
    ]);
    expect(await screen.findByText('Unknown')).toBeInTheDocument();
  });

  it('shows the status message through the status-details pattern', async () => {
    renderPage([
      {
        ...baseInit,
        status: {
          ...baseInit.status,
          state: NetworkClassState.FAILED,
          message: 'Registration for cudn_evpn is missing.',
        },
      },
    ]);

    expect(await screen.findByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('Message')).toBeInTheDocument();
    expect(screen.getByText('Registration for cudn_evpn is missing.')).toBeInTheDocument();
  });

  it('renders the tenant defaults card with the default security group rules', async () => {
    renderPage();

    expect(await screen.findByText('Tenant defaults')).toBeInTheDocument();
    expect(
      screen.getByText(
        "What every tenant's default network, subnet and security group got. Set at installation.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('Virtual network CIDR')).toBeInTheDocument();
    expect(screen.getAllByText('10.100.0.0/16').length).toBeGreaterThan(0);
    expect(screen.getByText('Subnet CIDR')).toBeInTheDocument();
    expect(screen.getByText('10.100.0.0/20')).toBeInTheDocument();

    expect(screen.getByText('Default security group rules')).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Direction' })).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Protocol' })).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Port range' })).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'CIDR' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Inbound' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Outbound' })).toBeInTheDocument();
    expect(screen.getAllByRole('cell', { name: 'All' })).toHaveLength(2);
    // Ports do not apply to the All protocol.
    expect(screen.getAllByRole('cell', { name: '—' })).toHaveLength(2);
  });

  it('shows a port range for TCP and UDP rules', async () => {
    renderPage([
      {
        ...baseInit,
        spec: {
          ...baseInit.spec,
          defaults: {
            virtualNetworkIpv4Cidr: '10.100.0.0/16',
            subnetIpv4Cidr: '10.100.0.0/20',
            ingressRules: [
              { protocol: Protocol.TCP, portFrom: 443, portTo: 443, ipv4Cidr: '0.0.0.0/0' },
            ],
            egressRules: [
              { protocol: Protocol.UDP, portFrom: 53, portTo: 54, ipv4Cidr: '0.0.0.0/0' },
            ],
          },
        },
      },
    ]);

    expect(await screen.findByRole('cell', { name: '443' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: '53-54' })).toBeInTheDocument();
  });

  it('shows No default security group rules. when both rule lists are empty', async () => {
    renderPage([
      {
        ...baseInit,
        spec: {
          ...baseInit.spec,
          defaults: {
            virtualNetworkIpv4Cidr: '10.100.0.0/16',
            subnetIpv4Cidr: '10.100.0.0/20',
          },
        },
      },
    ]);

    expect(await screen.findByText('No default security group rules.')).toBeInTheDocument();
    expect(screen.queryByRole('columnheader', { name: 'Direction' })).not.toBeInTheDocument();
  });

  it('renders the subnet address plan card with shares as percentages', async () => {
    renderPage();

    expect(await screen.findByText('Subnet address plan')).toBeInTheDocument();
    expect(
      screen.getByText(
        "How each subnet's addresses are split when it is created. Set at installation.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Range' })).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Share' })).toBeInTheDocument();
    expect(screen.getByRole('columnheader', { name: 'Used for' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: '50%' })).toBeInTheDocument();
    expect(screen.getAllByRole('cell', { name: '25%' })).toHaveLength(2);
    expect(screen.getByRole('cell', { name: 'Virtual machines' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Fabric' })).toBeInTheDocument();
    expect(screen.getByRole('cell', { name: 'Cluster ingress' })).toBeInTheDocument();
  });

  it('renders an actual zero share as 0% and a missing plan as dashes', async () => {
    const { unmount } = renderPage([
      {
        ...baseInit,
        spec: {
          ...baseInit.spec,
          addressPlan: { overlay: 0, fabric: 0.5, lbVip: 0.5 },
        },
      },
    ]);
    expect(await screen.findByRole('cell', { name: '0%' })).toBeInTheDocument();

    unmount();
    renderPage([
      {
        ...baseInit,
        spec: {
          defaults: {
            virtualNetworkIpv4Cidr: '10.100.0.0/16',
            subnetIpv4Cidr: '10.100.0.0/20',
          },
          eastWestCapabilities: { supportsEastWestEthernet: true },
        },
      },
    ]);
    // A missing address plan is not three zero shares.
    expect(await screen.findAllByRole('cell', { name: '—' })).toHaveLength(3);
    expect(screen.queryByRole('cell', { name: '0%' })).not.toBeInTheDocument();
  });

  it('replaces the cards when the request succeeds with no class', async () => {
    renderPage([]);

    expect(await screen.findByText('Network class has not been created yet.')).toBeInTheDocument();
    expect(screen.queryByText('Tenant defaults')).not.toBeInTheDocument();
    expect(screen.queryByText('Subnet address plan')).not.toBeInTheDocument();
  });

  it('shows the standard error state on a failed read', async () => {
    renderWithProviders(<NetworkClassPage />, {
      transportOverrides: {
        onNetworkClassList: () => {
          throw new ConnectError('Network class API is down', Code.Unavailable);
        },
      },
    });

    expect(await screen.findByText('An error occurred')).toBeInTheDocument();
    expect(screen.getByText('Network class API is down')).toBeInTheDocument();
    expect(screen.queryByText('Network class has not been created yet.')).not.toBeInTheDocument();
  });
});
