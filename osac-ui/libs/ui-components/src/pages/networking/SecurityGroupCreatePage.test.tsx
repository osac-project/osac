import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, within } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  SecurityGroupSchema,
  type SecurityGroupsCreateRequest,
  SecurityGroupsCreateResponseSchema,
  type VirtualNetwork,
  VirtualNetworkState,
} from '@osac/types';

import { SecurityGroupCreatePage } from './SecurityGroupCreatePage';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

// These pages type into every rule field and validate on each change.
vi.setConfig({ testTimeout: 20_000 });

const CREATE_PATH = '/networking/security-groups/create';

const readyNetwork = {
  id: 'vn-1',
  metadata: { name: 'app-net', project: 'team-a' },
  spec: { ipv4Cidr: '10.20.0.0/16' },
  status: { state: VirtualNetworkState.READY },
} as VirtualNetwork;

const pendingNetwork = {
  id: 'vn-2',
  metadata: { name: 'pending-net', project: 'team-a' },
  spec: { ipv4Cidr: '10.30.0.0/16' },
  status: { state: VirtualNetworkState.PENDING },
} as VirtualNetwork;

const renderPage = (options?: {
  routerEntries?: string[];
  virtualNetworks?: VirtualNetwork[];
  transportOverrides?: MockTransportOverrides;
}) =>
  renderWithProviders(
    <Routes>
      <Route path={CREATE_PATH} element={<SecurityGroupCreatePage />} />
      <Route path="/networking/security-groups/:id" element={<div>security-group-details</div>} />
      <Route path="/networking/security-groups" element={<div>security-groups-list</div>} />
      <Route path="/networking/virtual-networks/:id" element={<div>virtual-network-details</div>} />
    </Routes>,
    {
      routerEntries: options?.routerEntries ?? [CREATE_PATH],
      apiFixtures: {
        virtualNetworks: options?.virtualNetworks ?? [readyNetwork, pendingNetwork],
      },
      transportOverrides: options?.transportOverrides,
    },
  );

const section = (name: 'Inbound rules' | 'Outbound rules') =>
  within(screen.getByRole('group', { name }));

const addRule = async (
  user: ReturnType<typeof renderPage>['user'],
  name: 'Inbound rules' | 'Outbound rules',
) => {
  await user.click(section(name).getByRole('button', { name: 'Add rule' }));
};

const fillName = async (user: ReturnType<typeof renderPage>['user'], name: string) => {
  await user.type(screen.getByRole('textbox', { name: 'Name' }), name);
};

const chooseNetwork = async (
  user: ReturnType<typeof renderPage>['user'],
  label: string | RegExp,
) => {
  await user.click(screen.getByLabelText(/^Virtual network/));
  await user.click(screen.getByRole('option', { name: label }));
};

const fillRule = async (
  user: ReturnType<typeof renderPage>['user'],
  name: 'Inbound rules' | 'Outbound rules',
  values: { portFrom?: string; portTo?: string; cidr: string; protocol?: string },
) => {
  const scope = section(name);
  if (values.protocol) {
    await user.click(scope.getByLabelText(/^Protocol/));
    await user.click(screen.getByRole('option', { name: values.protocol }));
  }
  if (values.portFrom !== undefined) {
    await user.type(scope.getByLabelText('Port from'), values.portFrom);
  }
  if (values.portTo !== undefined) {
    await user.type(scope.getByLabelText('Port to'), values.portTo);
  }
  await user.clear(scope.getByLabelText(/IPv4 CIDR/));
  await user.type(scope.getByLabelText(/IPv4 CIDR/), values.cidr);
};

describe('SecurityGroupCreatePage', () => {
  it('renders the page, General section and both rule sections', async () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Create security group' })).toBeInTheDocument();
    expect(
      screen.getByText(
        'Workloads that use the group get these rules. You can change them later with Edit rules.',
      ),
    ).toBeInTheDocument();
    expect(await screen.findByRole('group', { name: 'General' })).toBeInTheDocument();
    expect(screen.getByRole('group', { name: 'Inbound rules' })).toBeInTheDocument();
    expect(screen.getByRole('group', { name: 'Outbound rules' })).toBeInTheDocument();
    expect(
      screen.getByText('Inbound traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Outbound traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create' })).toBeEnabled();
  });

  it('offers only ready virtual networks', async () => {
    const { user } = renderPage();
    await screen.findByLabelText(/^Virtual network/);

    await user.click(screen.getByLabelText(/^Virtual network/));

    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual([
      'app-net (10.20.0.0/16)',
    ]);
  });

  it('pre-fills and locks the network opened from a network', async () => {
    renderPage({ routerEntries: [`${CREATE_PATH}?virtualNetwork=vn-1`] });

    const network = await screen.findByLabelText(/^Virtual network/);
    expect(network).toHaveTextContent('app-net (10.20.0.0/16)');
    expect(network).toBeDisabled();
  });

  it('loads the locked network by id when the list page omits it', async () => {
    renderPage({
      routerEntries: [`${CREATE_PATH}?virtualNetwork=vn-1`],
      virtualNetworks: [pendingNetwork],
      transportOverrides: {
        onVirtualNetworkGet: () => ({ object: readyNetwork }),
      },
    });

    const network = await screen.findByLabelText(/^Virtual network/);
    expect(network).toHaveTextContent('app-net (10.20.0.0/16)');
    expect(network).toBeDisabled();
  });

  it('explains when the network it was opened from is not ready', async () => {
    renderPage({ routerEntries: [`${CREATE_PATH}?virtualNetwork=vn-2`] });

    expect(await screen.findByText('Virtual network is not ready')).toBeInTheDocument();
    expect(
      screen.getByText('Security groups can only be created in a ready virtual network.'),
    ).toBeInTheDocument();
    expect(screen.queryByRole('textbox', { name: 'Name' })).not.toBeInTheDocument();
  });

  it('adds and removes rule rows', async () => {
    const { user } = renderPage();
    await screen.findByLabelText(/^Virtual network/);

    await addRule(user, 'Inbound rules');
    await addRule(user, 'Inbound rules');
    expect(section('Inbound rules').getAllByLabelText(/^Protocol/)).toHaveLength(2);

    await user.click(section('Inbound rules').getAllByRole('button', { name: 'Remove' })[0]);
    expect(section('Inbound rules').getAllByLabelText(/^Protocol/)).toHaveLength(1);

    await user.click(section('Inbound rules').getByRole('button', { name: 'Remove' }));
    expect(
      section('Inbound rules').getByText('Inbound traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
  });

  it('shows ports only for TCP and UDP and never offers ICMP', async () => {
    const { user } = renderPage();
    await screen.findByLabelText(/^Virtual network/);
    await addRule(user, 'Inbound rules');

    const scope = section('Inbound rules');
    expect(scope.getByLabelText('Port from')).toBeInTheDocument();

    await user.click(scope.getByLabelText(/^Protocol/));
    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual([
      'TCP',
      'UDP',
      'All',
    ]);
    await user.click(screen.getByRole('option', { name: 'All' }));

    expect(scope.queryByLabelText('Port from')).not.toBeInTheDocument();
    expect(scope.queryByLabelText('Port to')).not.toBeInTheDocument();
  });

  it('requires ports and a canonical CIDR before it can create', async () => {
    const { user } = renderPage();
    await screen.findByLabelText(/^Virtual network/);

    await fillName(user, 'web-sg');
    await chooseNetwork(user, 'app-net (10.20.0.0/16)');
    await addRule(user, 'Inbound rules');

    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();

    await user.click(section('Inbound rules').getByLabelText('Port from'));
    await user.tab();
    expect(
      section('Inbound rules').getByText('Port From is required for TCP/UDP'),
    ).toBeInTheDocument();

    await fillRule(user, 'Inbound rules', {
      portFrom: '443',
      portTo: '443',
      cidr: '10.0.0.5/8',
    });
    await user.tab();
    expect(section('Inbound rules').getByText(/Use 10\.0\.0\.0\/8 instead\./)).toBeInTheDocument();
  });

  it('creates one group with the network project and both complete rule lists', async () => {
    let captured: SecurityGroupsCreateRequest | undefined;
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupCreate: (request) => {
          captured = request;
          return create(SecurityGroupsCreateResponseSchema, {
            object: create(SecurityGroupSchema, { ...request.object, id: 'sg-new' }),
          });
        },
      },
    });
    await screen.findByLabelText(/^Virtual network/);

    await fillName(user, 'web-sg');
    await chooseNetwork(user, 'app-net (10.20.0.0/16)');
    await addRule(user, 'Inbound rules');
    await fillRule(user, 'Inbound rules', { portFrom: '443', portTo: '443', cidr: '0.0.0.0/0' });
    await addRule(user, 'Outbound rules');
    await fillRule(user, 'Outbound rules', { protocol: 'All', cidr: '0.0.0.0/0' });

    await user.click(screen.getByRole('button', { name: 'Create' }));

    expect(
      await screen.findByText('security-group-details', {}, { timeout: 10_000 }),
    ).toBeInTheDocument();
    expect(captured?.object?.metadata?.name).toBe('web-sg');
    expect(captured?.object?.metadata?.project).toBe('team-a');
    expect(captured?.object?.spec?.virtualNetwork?.id).toBe('vn-1');
    expect(captured?.object?.spec?.ingress).toEqual([
      expect.objectContaining({ protocol: 1, portFrom: 443, portTo: 443, ipv4Cidr: '0.0.0.0/0' }),
    ]);
    expect(captured?.object?.spec?.egress).toEqual([
      expect.objectContaining({ protocol: 4, ipv4Cidr: '0.0.0.0/0' }),
    ]);
    expect(captured?.object?.spec?.egress?.[0]).not.toHaveProperty('portFrom');
  });

  it('shows a server rejection above the form and keeps the values', async () => {
    const { user } = renderPage({
      transportOverrides: {
        onSecurityGroupCreate: () => {
          throw new ConnectError('name already exists', Code.AlreadyExists);
        },
      },
    });
    await screen.findByLabelText(/^Virtual network/);

    await fillName(user, 'web-sg');
    await chooseNetwork(user, 'app-net (10.20.0.0/16)');
    await addRule(user, 'Inbound rules');
    await fillRule(user, 'Inbound rules', { portFrom: '443', portTo: '443', cidr: '0.0.0.0/0' });

    await user.click(screen.getByRole('button', { name: 'Create' }));

    expect(await screen.findByText('Failed to create security group')).toBeInTheDocument();
    expect(screen.getByText('name already exists')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('web-sg');
    expect(section('Inbound rules').getByLabelText('Port from')).toHaveValue(443);
  });

  it('returns to the referring network on Cancel', async () => {
    const { user } = renderPage({
      routerEntries: [`${CREATE_PATH}?virtualNetwork=vn-1`],
    });
    await screen.findByLabelText(/^Virtual network/);

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(screen.getByText('virtual-network-details')).toBeInTheDocument();
  });
});
