import { Route, Routes } from 'react-router-dom';
import { screen, within } from '@testing-library/react';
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

  it('shows Root for a group in the root project', () => {
    mockSecurityGroupResult(group({ metadata: { name: 'sg-web' } }));

    renderPage();

    expect(screen.getByText('Root')).toBeInTheDocument();
  });

  it('places Virtual network in the second column of the Details card', () => {
    renderPage();

    const detailsCard = screen.getByRole('heading', { name: 'Details' }).closest('.pf-v6-c-card');
    const columns = detailsCard?.querySelectorAll('.pf-v6-l-grid > .pf-v6-l-grid__item');

    expect(columns).toHaveLength(2);
    expect(columns?.[0]).toHaveTextContent('Status');
    expect(columns?.[1]).toHaveTextContent('Virtual network');
  });

  it('renders the Inbound rules and Outbound rules cards side by side', () => {
    renderPage();

    const inboundCard = screen
      .getByRole('heading', { name: 'Inbound rules (2)' })
      .closest('.pf-v6-c-card');
    const outboundCard = screen
      .getByRole('heading', { name: 'Outbound rules (1)' })
      .closest('.pf-v6-c-card');
    const grid = inboundCard?.closest('.pf-v6-l-grid');
    const columns = Array.from(
      grid?.querySelectorAll<HTMLElement>(':scope > .pf-v6-l-grid__item') ?? [],
    );

    expect(grid).not.toBeNull();
    expect(columns).toHaveLength(2);
    expect(columns[0]).toContainElement(inboundCard as HTMLElement);
    expect(columns[1]).toContainElement(outboundCard as HTMLElement);
    expect(inboundCard).toHaveClass('pf-m-full-height');
    expect(outboundCard).toHaveClass('pf-m-full-height');
  });

  it('labels a system-managed group and explains it', () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/default': 'true' }));

    renderPage();

    const heading = screen.getByRole('heading', { level: 1, name: 'sg-web' });
    expect(heading).toBeInTheDocument();
    expect(screen.getByText('System managed')).toBeInTheDocument();
    expect(
      screen.getByText(
        'This security group is managed by the system as a tenant default. You can edit its rules, but it cannot be deleted.',
      ),
    ).toBeInTheDocument();
  });

  it('labels an auto-created group and explains it', () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));

    renderPage();

    expect(screen.getByRole('heading', { level: 1, name: 'sg-web' })).toBeInTheDocument();
    expect(screen.getAllByText('Auto').length).toBeGreaterThan(0);
    expect(
      screen.getByText(
        'This security group was created automatically for the workload that uses it. Its rules cannot be edited, and it is deleted together with that workload.',
      ),
    ).toBeInTheDocument();
  });

  it('links an auto-created group to its owning cluster by name', () => {
    vi.mocked(resourceApi.useGetResource).mockImplementation(((
      service: { typeName: string },
      request: { id?: string },
    ) =>
      request?.id === 'cluster-1'
        ? {
            data: { object: { id: 'cluster-1', metadata: { name: 'my-cluster' } } },
            isLoading: false,
            error: null,
          }
        : {
            data: {
              object: withLabels({
                'osac.openshift.io/auto-created-for': 'cluster-1',
                'osac.openshift.io/auto-created-kind': 'cluster',
              }),
            },
            isLoading: false,
            error: null,
          }) as unknown as ReturnType<typeof resourceApi.useGetResource>);

    renderPage();

    expect(screen.getByText('Automatically created')).toBeInTheDocument();
    const link = screen.getByRole('link', { name: 'my-cluster' });
    expect(link).toHaveAttribute('href', '/clusters/cluster-1');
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

  it('separates the page header from the cards with a divider', () => {
    renderPage();

    expect(screen.getAllByRole('separator')).toHaveLength(1);
  });

  it('caps the rule card bodies and scrolls long lists', () => {
    renderPage();

    for (const name of ['Ingress rules', 'Egress rules']) {
      const body = screen.getByRole('grid', { name }).closest('.pf-v6-c-card__body');
      expect(body).toHaveStyle({ maxHeight: '22rem', overflowY: 'auto' });
    }
  });

  it('shows ingress and egress counts with empty states', async () => {
    mockSecurityGroupResult(
      group({ spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] } }),
    );

    const { user } = renderPage();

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

    const inboundCard = screen
      .getByRole('heading', { name: 'No inbound rules' })
      .closest('.pf-v6-c-card');
    await user.click(
      within(inboundCard as HTMLElement).getByRole('button', { name: 'Edit rules' }),
    );
    expect(await screen.findByRole('dialog')).toBeInTheDocument();
  });

  it('opens the Edit rules modal from the header action', async () => {
    const { user } = renderPage();

    await user.click(screen.getByRole('button', { name: 'Edit rules' }));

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
  it('disables Edit rules for an automatic group with the reason as a tooltip', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));
    const { user } = renderPage();

    const editButton = screen.getByRole('button', { name: 'Edit rules' });
    expect(editButton).toHaveAttribute('aria-disabled', 'true');

    await user.hover(editButton);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Automatic security group rules cannot be edited.',
    );
  });

  it('disables Delete for a system-managed group', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/default': 'true' }));
    const { user } = renderPage();

    const deleteButton = screen.getByRole('button', { name: /Delete/ });
    expect(deleteButton).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteButton);
    expect(await screen.findByRole('tooltip')).toHaveTextContent('System managed');
  });

  it('disables Delete for an auto-created group', async () => {
    mockSecurityGroupResult(withLabels({ 'osac.openshift.io/auto-created-for': 'vm-1' }));
    const { user } = renderPage();

    const deleteButton = screen.getByRole('button', { name: /Delete/ });
    expect(deleteButton).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteButton);
    expect(await screen.findByRole('tooltip')).toHaveTextContent('Auto');
  });

  it('disables Delete and names the workload that uses the group', async () => {
    vi.mocked(consumersApi.useSecurityGroupConsumers).mockReturnValue({
      consumers: [{ id: 'vm-1', name: 'web-1', kind: 'virtual machine' }],
      isLoading: false,
    });
    const { user } = renderPage();

    const deleteButton = screen.getByRole('button', { name: /Delete/ });
    expect(deleteButton).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteButton);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Used by virtual machine web-1. Delete it first.',
    );
  });

  it('opens and cancels the delete confirmation for an ordinary group', async () => {
    const { user } = renderPage();

    await user.click(screen.getByRole('button', { name: /Delete/ }));

    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: /Cancel/i }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
