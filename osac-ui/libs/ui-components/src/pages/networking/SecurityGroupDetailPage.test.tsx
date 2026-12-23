import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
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

vi.mock('../../api/use-resource', async (importOriginal) => {
  const actual = await importOriginal<typeof resourceApi>();
  return {
    ...actual,
    useGetResource: vi.fn(),
    useListResource: vi.fn(),
    useDeleteResource: vi.fn(),
  };
});

const pageElement = () => (
  <MemoryRouter initialEntries={['/networking/security-groups/sg-1']}>
    <Routes>
      <Route path="/networking/security-groups" element={<div>security-groups-list</div>} />
      <Route
        path="/networking/security-groups/:id/edit-rules"
        element={<div>edit-rules-page</div>}
      />
      <Route path="/networking/security-groups/:id" element={<SecurityGroupDetailPage />} />
      <Route path="/networking/virtual-networks/:id" element={<div>virtual-network-page</div>} />
    </Routes>
  </MemoryRouter>
);

const renderPage = () => render(pageElement());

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
  metadata: { name: 'sg-web' },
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
  });

  it('renders the breadcrumb and title', () => {
    renderPage();

    expect(screen.getByRole('button', { name: /Security groups/i })).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'sg-web' })).toBeInTheDocument();
  });

  it('disables Delete while the security group is loading', () => {
    vi.mocked(resourceApi.useGetResource).mockReturnValue({
      data: undefined,
      isLoading: true,
      error: null,
    } as unknown as ReturnType<typeof resourceApi.useGetResource>);

    renderPage();

    expect(screen.getByRole('button', { name: /^Delete$/ })).toHaveAttribute(
      'aria-disabled',
      'true',
    );
  });

  it('disables Delete for a default security group', async () => {
    mockSecurityGroupResult(
      group({
        metadata: {
          ...mockSecurityGroup.metadata,
          labels: { 'osac.openshift.io/default': 'true' },
        },
      }),
    );

    const user = userEvent.setup();
    renderPage();

    const deleteButton = screen.getByRole('button', { name: /^Delete$/ });
    expect(deleteButton).toHaveAttribute('aria-disabled', 'true');

    await user.click(deleteButton);
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });

  it('renders Details and Rules tabs only', () => {
    renderPage();

    expect(screen.getByRole('tab', { name: 'Details' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Rules' })).toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: /Inbound Rules/i })).not.toBeInTheDocument();
    expect(screen.queryByRole('tab', { name: /Outbound Rules/i })).not.toBeInTheDocument();
  });

  it('shows read-only rule counts and tables on the Rules tab', async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('tab', { name: 'Rules' }));

    const panel = within(screen.getByRole('tabpanel'));
    expect(panel.getByRole('heading', { name: 'Inbound rules (2)' })).toBeInTheDocument();
    expect(panel.getByRole('heading', { name: 'Outbound rules (1)' })).toBeInTheDocument();
    expect(panel.getAllByText('TCP')).toHaveLength(2);
    expect(panel.getByText('80')).toBeInTheDocument();
    expect(panel.getByText('443')).toBeInTheDocument();
    expect(panel.getByText('All')).toBeInTheDocument();

    expect(panel.queryByRole('button', { name: /Add rule/i })).not.toBeInTheDocument();
    expect(panel.queryByRole('button', { name: /Edit/i })).not.toBeInTheDocument();
    expect(panel.queryByRole('button', { name: /Delete/i })).not.toBeInTheDocument();
  });

  it('opens the Rules tab from ?tab=rules', () => {
    render(
      <MemoryRouter initialEntries={['/networking/security-groups/sg-1?tab=rules']}>
        <Routes>
          <Route path="/networking/security-groups/:id" element={<SecurityGroupDetailPage />} />
        </Routes>
      </MemoryRouter>,
    );

    expect(screen.getByRole('tab', { name: 'Rules' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('heading', { name: 'Inbound rules (2)' })).toBeInTheDocument();
  });

  it('shows the FAILED alert with the API message', () => {
    mockSecurityGroupResult(
      group({ status: { state: SecurityGroupState.FAILED, message: 'Network error' } }),
    );

    renderPage();

    const alertTitle = screen.getByText('Provisioning failed');
    const alert = alertTitle.closest('.pf-v6-c-alert') as HTMLElement;
    expect(within(alert).getByText('Network error')).toBeInTheDocument();
  });

  it('opens the edit rules page for a READY group', async () => {
    const user = userEvent.setup();
    renderPage();

    const editRules = screen.getByRole('button', { name: 'Edit rules' });
    expect(editRules).not.toHaveAttribute('aria-disabled');

    await user.click(editRules);
    expect(screen.getByText('edit-rules-page')).toBeInTheDocument();
  });

  it('keeps the default security group rules editable', () => {
    mockSecurityGroupResult(
      group({
        metadata: {
          ...mockSecurityGroup.metadata,
          labels: { 'osac.openshift.io/default': 'true' },
        },
      }),
    );

    renderPage();

    expect(screen.getByRole('button', { name: 'Edit rules' })).not.toHaveAttribute('aria-disabled');
  });

  it('enables Edit rules for a FAILED group', () => {
    mockSecurityGroupResult(group({ status: { state: SecurityGroupState.FAILED } }));

    renderPage();

    expect(screen.getByRole('button', { name: 'Edit rules' })).not.toHaveAttribute('aria-disabled');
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

    const editRules = screen.getByRole('button', { name: 'Edit rules' });
    expect(editRules).toHaveAttribute('aria-disabled', 'true');

    await user.click(editRules);
    expect(screen.queryByText('edit-rules-page')).not.toBeInTheDocument();

    await user.hover(editRules);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(reason);
  });

  it('does not navigate to edit rules while the group is loading', async () => {
    vi.mocked(resourceApi.useGetResource).mockReturnValue({
      data: undefined,
      isLoading: true,
      error: null,
    } as unknown as ReturnType<typeof resourceApi.useGetResource>);
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('button', { name: 'Edit rules' }));
    await waitFor(() => expect(screen.queryByText('edit-rules-page')).not.toBeInTheDocument());
  });

  it('opens and cancels the delete confirmation', async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole('button', { name: /^Delete$/ }));
    expect(screen.getByRole('dialog')).toBeInTheDocument();

    await user.click(within(screen.getByRole('dialog')).getByRole('button', { name: /Cancel/i }));
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  });
});
