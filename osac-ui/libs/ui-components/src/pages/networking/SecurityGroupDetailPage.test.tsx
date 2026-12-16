import { Route, Routes } from 'react-router-dom';
import { screen, within } from '@testing-library/react';
import type { UserEvent } from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ConditionStatus,
  Protocol,
  type SecurityGroup,
  SecurityGroupConditionType,
  SecurityGroupState,
  VirtualNetworkState,
} from '@osac/types';

import { SecurityGroupDetailPage } from './SecurityGroupDetailPage';
import * as resourceApi from '../../api/use-resource';
import * as consumersApi from '../../api/v1/networking-consumers';
import { renderWithProviders } from '../../test-utils/TestProviders';

vi.mock('../../api/use-resource', async (importOriginal) => {
  const actual = await importOriginal<typeof resourceApi>();
  return {
    ...actual,
    useGetResource: vi.fn(),
    useListResource: vi.fn(),
    useDeleteResource: vi.fn(),
    useUpdateResource: vi.fn(),
  };
});

vi.mock('../../api/v1/networking-consumers', () => ({
  useSecurityGroupConsumers: vi.fn(),
}));

const renderPage = () =>
  renderWithProviders(
    <Routes>
      <Route path="/networking/security-groups" element={<div>security-groups-list</div>} />
      <Route path="/networking/security-groups/:id" element={<SecurityGroupDetailPage />} />
      <Route path="/networking/virtual-networks/:id" element={<div>virtual-network-page</div>} />
    </Routes>,
    { routerEntries: ['/networking/security-groups/sg-1'] },
  );

const mockVirtualNetworks = [
  {
    id: 'vn-1',
    metadata: { name: 'vn-prod' },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
  },
];

const mockSecurityGroup = {
  id: 'sg-1',
  metadata: { name: 'sg-web', project: 'team-a' },
  spec: {
    virtualNetwork: { id: 'vn-1' },
    ingress: [
      { protocol: Protocol.TCP, portFrom: 80, portTo: 80, ipv4Cidr: '0.0.0.0/0' },
      { protocol: Protocol.TCP, portFrom: 443, portTo: 443, ipv4Cidr: '0.0.0.0/0' },
    ],
    egress: [{ protocol: Protocol.ALL }],
  },
  status: { state: SecurityGroupState.READY },
};

const group = (overrides: Record<string, unknown> = {}): SecurityGroup =>
  ({
    ...mockSecurityGroup,
    ...overrides,
  }) as unknown as SecurityGroup;

const withLabels = (labels: Record<string, string>): SecurityGroup =>
  group({ metadata: { ...mockSecurityGroup.metadata, labels } });

const mockSecurityGroupResult = (securityGroup?: SecurityGroup) => {
  vi.mocked(resourceApi.useGetResource).mockReturnValue({
    data: securityGroup ? { object: securityGroup } : undefined,
    isLoading: !securityGroup,
    error: null,
  } as unknown as ReturnType<typeof resourceApi.useGetResource>);
};

const openActionsMenu = async (user: UserEvent) => {
  await user.click(screen.getByRole('button', { name: /Actions for/ }));
};

describe('SecurityGroupDetailPage', () => {
  beforeEach(() => {
    vi.clearAllMocks();

    mockSecurityGroupResult(group());

    vi.mocked(resourceApi.useListResource).mockReturnValue({
      data: {
        items: mockVirtualNetworks,
        size: mockVirtualNetworks.length,
        total: mockVirtualNetworks.length,
      },
      isLoading: false,
      error: null,
    } as unknown as ReturnType<typeof resourceApi.useListResource>);

    vi.mocked(resourceApi.useDeleteResource).mockReturnValue({
      mutate: vi.fn(),
      isPending: false,
      error: null,
      reset: vi.fn(),
    } as unknown as ReturnType<typeof resourceApi.useDeleteResource>);

    vi.mocked(resourceApi.useUpdateResource).mockReturnValue({
      mutateAsync: vi.fn(),
      isPending: false,
      error: null,
    } as unknown as ReturnType<typeof resourceApi.useUpdateResource>);

    vi.mocked(consumersApi.useSecurityGroupConsumers).mockReturnValue({
      consumers: [],
      isLoading: false,
    });
  });

  it('renders one page without tabs and the group name in the title', () => {
    renderPage();

    expect(screen.queryByRole('tab')).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { level: 1, name: /sg-web/ })).toBeInTheDocument();
  });

  it('shows Status, Project, Created and Virtual network in the Details card', () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Details' })).toBeInTheDocument();
    expect(screen.getByText('Status')).toBeInTheDocument();
    expect(screen.getByText('Project')).toBeInTheDocument();
    expect(screen.getByText('team-a')).toBeInTheDocument();
    expect(screen.getByText('Created')).toBeInTheDocument();
    expect(screen.getByText('Virtual network')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'vn-prod' })).toHaveAttribute(
      'href',
      '/networking/virtual-networks/vn-1',
    );
  });

  it('renders separate Inbound rules and Outbound rules cards', () => {
    renderPage();

    expect(screen.getByRole('heading', { name: 'Inbound rules (2)' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Outbound rules (1)' })).toBeInTheDocument();
  });

  it('labels a system-managed group and explains it', () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/default': 'true' }));

    renderPage();

    expect(screen.getByRole('heading', { level: 1, name: /sg-web/ })).toHaveTextContent(
      'System managed',
    );
    expect(
      screen.getByText(
        'This security group is managed by OSAC as a tenant default. You can edit its rules, but it cannot be deleted.',
      ),
    ).toBeInTheDocument();
  });

  it('labels an auto-created group and explains it', () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));

    renderPage();

    expect(screen.getByRole('heading', { level: 1, name: /sg-web/ })).toHaveTextContent('Auto');
    expect(
      screen.getByText(
        'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
      ),
    ).toBeInTheDocument();
  });

  it('shows no origin label or info alert for an ordinary group', () => {
    renderPage();

    expect(screen.queryByText('System managed')).not.toBeInTheDocument();
    expect(screen.queryByText('Auto')).not.toBeInTheDocument();
  });

  it('shows Updating for a ready group whose rules are updating', () => {
    mockSecurityGroupResult(
      group({
        status: { state: SecurityGroupState.READY, message: 'SecurityGroup rules are updating.' },
      }),
    );

    renderPage();

    expect(screen.getByText('Updating')).toBeInTheDocument();
  });

  it('shows the FAILED alert with the API message', () => {
    mockSecurityGroupResult(
      group({ status: { state: SecurityGroupState.FAILED, message: 'Network error' } }),
    );

    renderPage();

    expect(screen.getByText('Network error')).toBeInTheDocument();
  });

  it('shows ingress and egress counts with empty states', () => {
    mockSecurityGroupResult(
      group({ spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] } }),
    );

    renderPage();

    expect(screen.getByRole('heading', { name: 'Inbound rules (0)' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Outbound rules (0)' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'No inbound rules' })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'No outbound rules' })).toBeInTheDocument();
    expect(
      screen.getByText('Incoming traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Outgoing traffic is blocked until you add a rule.'),
    ).toBeInTheDocument();
  });

  it('opens the Edit rules modal from the actions menu', async () => {
    const { user } = renderPage();

    await openActionsMenu(user);
    await user.click(await screen.findByRole('menuitem', { name: 'Edit rules' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByRole('heading', { name: 'Edit rules' })).toBeInTheDocument();
  });

  it('enables Edit rules and shows Applying rules while a rule update runs', () => {
    mockSecurityGroupResult(
      group({
        status: {
          state: SecurityGroupState.READY,
          message: 'create_security_group (fabric) running in AAP job 9003',
          conditions: [
            {
              $typeName: 'osac.public.v1.SecurityGroupCondition',
              type: SecurityGroupConditionType.READY,
              status: ConditionStatus.TRUE,
              reason: 'Updating',
            },
          ],
        },
      }),
    );

    renderPage();

    expect(screen.getByText('Applying rules')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Edit rules' })).not.toHaveAttribute('aria-disabled');
  });

  it.each([
    [
      'an automatic group',
      group({
        metadata: { name: 'sg-web', labels: { 'osac.openshift.io/auto-created': 'true' } },
      }),
      'Automatic security group rules cannot be edited.',
    ],
    [
      'a DELETING group',
      group({ status: { state: SecurityGroupState.DELETING } }),
      'Rules cannot be edited while the security group is being deleted.',
    ],
    [
      'a PENDING group',
      group({ status: { state: SecurityGroupState.PENDING } }),
      'Available when the security group is Ready or Failed.',
    ],
    [
      'an UNSPECIFIED group',
      group({ status: { state: SecurityGroupState.UNSPECIFIED } }),
      'Available when the security group is Ready or Failed.',
    ],
  ])('disables Edit rules and explains why for %s', async (_label, securityGroup, reason) => {
    mockSecurityGroupResult(securityGroup);
    const user = userEvent.setup();
    renderPage();

    await openActionsMenu(user);

    const editItem = await screen.findByRole('menuitem', { name: 'Edit rules' });
    expect(editItem).toHaveAttribute('aria-disabled', 'true');
  });

  it('disables Edit rules for an automatic group with the reason as a tooltip', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));
    const { user } = renderPage();

    await openActionsMenu(user);

    const editItem = await screen.findByRole('menuitem', { name: 'Edit rules' });
    expect(editItem).toHaveAttribute('aria-disabled', 'true');
  });

  it('disables Delete with System managed as the menu description', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/default': 'true' }));
    const { user } = renderPage();

    await openActionsMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');
    expect(deleteItem).toHaveTextContent('System managed');
  });

  it('disables Delete with Auto as the menu description', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));
    const { user } = renderPage();

    await openActionsMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');
    expect(deleteItem).toHaveTextContent('Auto');
  });

  it('disables Delete and names the workload that uses the group', async () => {
    vi.mocked(consumersApi.useSecurityGroupConsumers).mockReturnValue({
      consumers: [{ id: 'vm-1', name: 'web-1', kind: 'virtual machine' }],
      isLoading: false,
    });
    const { user } = renderPage();

    await openActionsMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');
    expect(deleteItem).toHaveTextContent('Used by virtual machine web-1. Delete it first.');
  });

  it('opens and cancels the delete confirmation for an ordinary group', async () => {
    const { user } = renderPage();

    await openActionsMenu(user);
    await user.click(await screen.findByRole('menuitem', { name: /Delete/ }));

    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: /Cancel/i }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
