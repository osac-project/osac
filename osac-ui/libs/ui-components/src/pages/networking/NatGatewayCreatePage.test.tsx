import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { ExternalIP, ExternalIPPool, NATGateway, Project, VirtualNetwork } from '@osac/types';
import {
  ExternalIPPoolSchema,
  ExternalIPSchema,
  ExternalIPState,
  ExternalIPsCreateResponseSchema,
  ExternalIPsGetResponseSchema,
  IPFamily,
  NATGatewaySchema,
  NATGatewayState,
  NATGatewaysCreateRequest,
  NATGatewaysCreateResponseSchema,
  ProjectState,
  VirtualNetworkSchema,
  VirtualNetworkState,
} from '@osac/types';

import NatGatewayCreatePage from './NatGatewayCreatePage';
import type { MockTransportOverrides } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const LIST_PATH = '/networking/nat-gateways';

const mockNavigate = vi.fn();
vi.mock('react-router-dom', async (importOriginal) => {
  const actual = await importOriginal<typeof import('react-router-dom')>();
  return {
    ...actual,
    useNavigate: () => mockNavigate,
    useBlocker: () => ({ state: 'unblocked' as const }),
  };
});

const makeNetwork = (
  id: string,
  name: string,
  options: { project?: string; state?: VirtualNetworkState; labels?: Record<string, string> } = {},
): VirtualNetwork =>
  create(VirtualNetworkSchema, {
    id,
    metadata: { name, project: options.project ?? 'default', labels: options.labels },
    spec: { ipv4Cidr: `10.0.${id.charCodeAt(3)}.0/16` },
    status: { state: options.state ?? VirtualNetworkState.READY },
  });

const makeExternalIp = (
  id: string,
  name: string,
  options: {
    address?: string;
    attached?: boolean;
    project?: string;
    labels?: Record<string, string>;
    state?: ExternalIPState;
  } = {},
): ExternalIP =>
  create(ExternalIPSchema, {
    id,
    metadata: { name, project: options.project ?? 'default', labels: options.labels },
    status: {
      state: options.state ?? ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED,
      address: options.address ?? '203.0.113.10',
      attached: options.attached ?? false,
    },
  });

const makePool = (id: string, name: string): ExternalIPPool =>
  create(ExternalIPPoolSchema, {
    id,
    metadata: { name },
    spec: { ipFamily: IPFamily.IP_FAMILY_IPV4 },
    status: { available: 8n },
  });

const networks = [
  makeNetwork('vn-1', 'edge-net'),
  // Default networks are never offered.
  makeNetwork('vn-2', 'default-net', { labels: { 'osac.openshift.io/default': 'true' } }),
  // A network whose gateway is still deleting keeps counting as taken.
  makeNetwork('vn-3', 'deleting-gw-net'),
  // A non-ready network is never offered.
  makeNetwork('vn-4', 'pending-net', { state: VirtualNetworkState.PENDING }),
  // A second eligible network in another project.
  makeNetwork('vn-9', 'team-net', { project: 'team-a' }),
];

const natGateways: NATGateway[] = [
  create(NATGatewaySchema, {
    id: 'nat-3',
    metadata: { name: 'going-away', project: 'default' },
    spec: { virtualNetwork: { id: 'vn-3' }, externalIp: { id: 'eip-4' } },
    status: { state: NATGatewayState.NAT_GATEWAY_STATE_DELETING },
  }),
];

const externalIps = [
  makeExternalIp('eip-1', 'edge-ip', { address: '203.0.113.10' }),
  // Attached addresses are never offered; NAT-consumed and Auto ones stay in
  // the list until the shared eligibility lookup lands.
  makeExternalIp('eip-2', 'attached-ip', { attached: true }),
  makeExternalIp('eip-4', 'nat-ip', { attached: false }),
  makeExternalIp('eip-5', 'auto-ip', { labels: { 'osac.openshift.io/auto-created': 'true' } }),
];

type RenderOptions = {
  ips?: ExternalIP[];
  transportOverrides?: MockTransportOverrides;
};

const renderPage = (options?: RenderOptions) =>
  renderWithProviders(<NatGatewayCreatePage />, {
    transportOverrides: options?.transportOverrides,
    apiFixtures: {
      virtualNetworks: networks,
      natGateways,
      externalIps: options?.ips ?? externalIps,
      externalIpPools: [makePool('pool-1', 'public-edge')],
      projects: [
        {
          id: 'p-1',
          metadata: { name: 'default' },
          spec: { title: 'Default' },
          status: { state: ProjectState.ACTIVE },
        } as Project,
      ],
    },
    routerEntries: [LIST_PATH],
    session: { role: 'tenant-user' },
  });

const selectNetwork = async (user: ReturnType<typeof renderPage>['user']) => {
  await waitFor(() => {
    expect(screen.getByLabelText(/^Virtual network/)).not.toBeDisabled();
  });
  await user.click(screen.getByLabelText(/^Virtual network/));
  await user.click(screen.getByRole('option', { name: 'edge-net (10.0.49.0/16)' }));
};

// The picker stays disabled until the consumer lookup resolves; an early
// click would be a no-op.
const openExternalIpPicker = async (user: ReturnType<typeof renderPage>['user']) => {
  await waitFor(() => {
    expect(document.getElementById('nat-gateway-external-ip')?.hasAttribute('disabled')).toBe(
      false,
    );
  });
  await user.click(screen.getByLabelText(/^External IP/));
};

const selectExternalIp = async (user: ReturnType<typeof renderPage>['user']) => {
  await openExternalIpPicker(user);
  await user.click(screen.getByRole('option', { name: 'edge-ip · 203.0.113.10' }));
};

describe('NatGatewayCreatePage', () => {
  beforeEach(() => {
    mockNavigate.mockReset();
  });

  it('renders the breadcrumb and the field order', async () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Create NAT gateway' })).toBeInTheDocument();
    expect(screen.getByText('NAT gateways')).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByLabelText(/^Virtual network/)).not.toBeDisabled();
    });
    expect(screen.getByRole('textbox', { name: 'Name' })).toBeInTheDocument();
    expect(screen.getByLabelText(/^External IP/)).toBeInTheDocument();
  });

  it('disables the external IP picker until a network is selected', async () => {
    const { user } = renderPage();

    // The create option must not be reachable without a network: clicking it
    // before one is selected would queue a modal that pops open later.
    await waitFor(() => {
      expect(document.getElementById('nat-gateway-external-ip')?.hasAttribute('disabled')).toBe(
        true,
      );
    });

    await selectNetwork(user);
    await waitFor(() => {
      expect(document.getElementById('nat-gateway-external-ip')?.hasAttribute('disabled')).toBe(
        false,
      );
    });
  });

  it('offers only ready, non-default networks without a gateway', async () => {
    const { user } = renderPage();

    await waitFor(() => {
      expect(screen.getByLabelText(/^Virtual network/)).not.toBeDisabled();
    });
    await user.click(screen.getByLabelText(/^Virtual network/));

    expect(screen.getByRole('option', { name: /edge-net/ })).toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /default-net/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /deleting-gw-net/ })).not.toBeInTheDocument();
    expect(screen.queryByRole('option', { name: /pending-net/ })).not.toBeInTheDocument();
  });

  it('shows the gateway-lookup error instead of a false empty state', async () => {
    renderPage({
      transportOverrides: {
        onNatGatewayList: () => {
          throw new ConnectError('nat gateways unavailable', Code.Unavailable);
        },
      },
    });

    expect(await screen.findByText('Failed to load NAT gateways')).toBeInTheDocument();
    expect(screen.getByText('nat gateways unavailable')).toBeInTheDocument();
    expect(screen.queryByText('No eligible virtual networks available')).not.toBeInTheDocument();
  });

  it('offers the unattached addresses of the network project, followed by the create action', async () => {
    const { user } = renderPage();

    await selectNetwork(user);
    await openExternalIpPicker(user);

    const options = screen.getAllByRole('option');
    expect(options.map((option) => option.textContent)).toEqual([
      'edge-ip · 203.0.113.10',
      'nat-ip · 203.0.113.10',
      'auto-ip · 203.0.113.10',
      'Create external IP',
    ]);
  });

  it('shows the no-unused state with only the create action', async () => {
    const { user } = renderPage({
      ips: [makeExternalIp('eip-2', 'attached-ip', { attached: true })],
    });

    await selectNetwork(user);
    await openExternalIpPicker(user);
    await waitFor(() => {
      expect(screen.getByText('No unused external IP. Create one.')).toBeInTheDocument();
    });
    expect(screen.getAllByRole('option').map((option) => option.textContent)).toEqual([
      'Create external IP',
    ]);
  });

  it('creates the gateway with the network project and reference ids', async () => {
    const onNatGatewayCreate = vi.fn((req: NATGatewaysCreateRequest) =>
      create(NATGatewaysCreateResponseSchema, { object: { id: 'nat-1', ...req.object } }),
    );
    const { user } = renderPage({
      transportOverrides: { onNatGatewayCreate },
    });

    await selectNetwork(user);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'edge-nat');
    await selectExternalIp(user);
    await user.click(screen.getByRole('button', { name: 'Create NAT gateway' }));

    await waitFor(() => {
      expect(onNatGatewayCreate).toHaveBeenCalledTimes(1);
    });
    expect(onNatGatewayCreate.mock.calls[0][0].object).toMatchObject({
      metadata: { name: 'edge-nat', project: 'default' },
      spec: { virtualNetwork: { id: 'vn-1' }, externalIp: { id: 'eip-1' } },
    });
    await waitFor(() => {
      expect(mockNavigate).toHaveBeenCalledWith('/networking/virtual-networks/vn-1');
    });
  });

  it('clears a selected IP that does not match a newly selected network', async () => {
    const { user } = renderPage({
      ips: [
        makeExternalIp('eip-1', 'edge-ip', { address: '203.0.113.10', project: 'default' }),
        makeExternalIp('eip-9', 'team-ip', { address: '203.0.113.99', project: 'team-a' }),
      ],
    });

    await selectNetwork(user);
    await selectExternalIp(user);
    await waitFor(() => {
      const input = document.querySelector<HTMLInputElement>('#nat-gateway-external-ip input');
      expect(input?.value).toBe('edge-ip · 203.0.113.10');
    });

    // Switch to a network of another project: the selection is revalidated.
    await user.click(screen.getByLabelText(/^Virtual network/));
    await user.click(screen.getByRole('option', { name: 'team-net (10.0.57.0/16)' }));

    await waitFor(() => {
      const input = document.querySelector<HTMLInputElement>('#nat-gateway-external-ip input');
      expect(input?.value ?? '').toBe('');
    });
  });

  it('clears a picked address whose project does not match the selected network', async () => {
    // The create response reports another project than the selected network:
    // the guard clears the mismatched selection, so a cross-project gateway
    // cannot be submitted.
    const createdIp = makeExternalIp('eip-new', 'inline-ip', {
      address: '203.0.113.77',
      project: 'team-a',
      state: ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED,
    });
    const onExternalIpCreate = vi.fn(() =>
      create(ExternalIPsCreateResponseSchema, { object: createdIp }),
    );
    const onExternalIpGet = vi.fn(() =>
      create(ExternalIPsGetResponseSchema, { object: createdIp }),
    );
    const { user } = renderPage({
      transportOverrides: { onExternalIpCreate, onExternalIpGet },
    });

    // edge-net belongs to the default project.
    await selectNetwork(user);
    await openExternalIpPicker(user);
    await user.click(screen.getByRole('option', { name: 'Create external IP' }));
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'inline-ip');
    await waitFor(() => {
      expect(within(dialog).getByPlaceholderText('Select an external IP pool')).toHaveValue(
        'public-edge',
      );
    });
    await user.click(within(dialog).getByRole('button', { name: 'Create external IP' }));

    expect(onExternalIpCreate).toHaveBeenCalledTimes(1);
    await waitFor(() => {
      const input = document.querySelector<HTMLInputElement>('#nat-gateway-external-ip input');
      expect(input?.value ?? '').toBe('');
    });
  }, 15000);

  it('selects an inline-created IP by id without resetting the form', async () => {
    const createdIp = makeExternalIp('eip-new', 'inline-ip', {
      address: '',
      state: ExternalIPState.EXTERNAL_IP_STATE_PENDING,
    });
    const onExternalIpCreate = vi.fn(() =>
      create(ExternalIPsCreateResponseSchema, { object: createdIp }),
    );
    let getCalls = 0;
    const onExternalIpGet = vi.fn((req: { id: string }) => {
      getCalls += 1;
      return create(ExternalIPsGetResponseSchema, {
        object: makeExternalIp(req.id, 'inline-ip', {
          address: '203.0.113.77',
          state:
            getCalls === 1
              ? ExternalIPState.EXTERNAL_IP_STATE_PENDING
              : ExternalIPState.EXTERNAL_IP_STATE_ALLOCATED,
        }),
      });
    });
    const onNatGatewayCreate = vi.fn((req: NATGatewaysCreateRequest) =>
      create(NATGatewaysCreateResponseSchema, { object: { id: 'nat-1', ...req.object } }),
    );
    const { user } = renderPage({
      transportOverrides: { onExternalIpCreate, onExternalIpGet, onNatGatewayCreate },
    });

    await selectNetwork(user);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'edge-nat');
    await openExternalIpPicker(user);
    await user.click(screen.getByRole('option', { name: 'Create external IP' }));

    // The modal opens with the network project as plain text.
    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('default')).toBeInTheDocument();

    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'inline-ip');
    await waitFor(() => {
      expect(within(dialog).getByPlaceholderText('Select an external IP pool')).toHaveValue(
        'public-edge',
      );
    });
    await user.click(within(dialog).getByRole('button', { name: 'Create external IP' }));

    // The returned IP is selected by id; the gateway name and network stay.
    expect(await screen.findByText('Allocating external IP address…')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('edge-nat');
    const ipInput = await waitFor(() => {
      const input = document.querySelector<HTMLInputElement>('#nat-gateway-external-ip input');
      expect(input).not.toBeNull();
      expect(input?.value).toBe('inline-ip · —');
      return input;
    });
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    expect(ipInput).toHaveFocus();

    // Submission stays blocked while the allocation is pending.
    expect(screen.getByRole('button', { name: 'Create NAT gateway' })).toBeDisabled();

    // Once the allocation settles, submission sends the new IP reference.
    await waitFor(
      () => {
        expect(screen.getByRole('button', { name: 'Create NAT gateway' })).toBeEnabled();
      },
      { timeout: 8000 },
    );
    await user.click(screen.getByRole('button', { name: 'Create NAT gateway' }));

    await waitFor(() => {
      expect(onNatGatewayCreate).toHaveBeenCalledTimes(1);
    });
    expect(onNatGatewayCreate.mock.calls[0][0].object).toMatchObject({
      metadata: { name: 'edge-nat', project: 'default' },
      spec: { virtualNetwork: { id: 'vn-1' }, externalIp: { id: 'eip-new' } },
    });
  }, 15000);

  it('shows an allocation failure for a pending inline IP', async () => {
    const createdIp = makeExternalIp('eip-fail', 'inline-ip', {
      state: ExternalIPState.EXTERNAL_IP_STATE_PENDING,
    });
    const onExternalIpCreate = vi.fn(() =>
      create(ExternalIPsCreateResponseSchema, { object: createdIp }),
    );
    const onExternalIpGet = vi.fn((req: { id: string }) =>
      create(ExternalIPsGetResponseSchema, {
        object: makeExternalIp(req.id, 'inline-ip', {
          state: ExternalIPState.EXTERNAL_IP_STATE_FAILED,
        }),
      }),
    );
    const { user } = renderPage({
      transportOverrides: { onExternalIpCreate, onExternalIpGet },
    });

    await selectNetwork(user);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'edge-nat');
    await openExternalIpPicker(user);
    await user.click(screen.getByRole('option', { name: 'Create external IP' }));
    const dialog = await screen.findByRole('dialog');
    await user.type(within(dialog).getByRole('textbox', { name: 'Name' }), 'inline-ip');
    await user.click(within(dialog).getByRole('button', { name: 'Create external IP' }));

    await waitFor(
      () => {
        expect(screen.getByText('Failed to allocate external IP')).toBeInTheDocument();
      },
      { timeout: 8000 },
    );
    expect(screen.getByRole('button', { name: 'Create NAT gateway' })).toBeDisabled();
  }, 15000);

  it('cancels back to the NAT gateways list without creating', async () => {
    const onNatGatewayCreate = vi.fn();
    const { user } = renderPage({ transportOverrides: { onNatGatewayCreate } });

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    expect(onNatGatewayCreate).not.toHaveBeenCalled();
    expect(mockNavigate).toHaveBeenCalledWith(LIST_PATH);
  });

  it('keeps the values and shows the error when the gateway create fails', async () => {
    const { user } = renderPage({
      transportOverrides: {
        onNatGatewayCreate: () => {
          throw new ConnectError('network not ready', Code.FailedPrecondition);
        },
      },
    });

    await selectNetwork(user);
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'edge-nat');
    await selectExternalIp(user);
    await user.click(screen.getByRole('button', { name: 'Create NAT gateway' }));

    expect(await screen.findByText('Failed to create NAT gateway')).toBeInTheDocument();
    expect(screen.getByText('network not ready')).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('edge-nat');
    expect(mockNavigate).not.toHaveBeenCalled();
  });
});
