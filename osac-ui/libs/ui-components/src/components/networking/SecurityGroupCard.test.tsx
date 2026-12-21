import { screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it } from 'vitest';

import {
  type SecurityGroup,
  SecurityGroupState,
  type VirtualNetwork,
  VirtualNetworkState,
} from '@osac/types';

import SecurityGroupCard from './SecurityGroupCard';
import { renderWithProviders } from '../../test-utils/TestProviders';

const networks = new Map<string, VirtualNetwork>([
  [
    'vn-1',
    {
      id: 'vn-1',
      metadata: { name: 'app-net' },
      status: { state: VirtualNetworkState.READY },
    } as VirtualNetwork,
  ],
]);

const makeGroup = (overrides: Record<string, unknown> = {}) =>
  ({
    id: 'sg-1',
    metadata: { name: 'sg-web', project: 'web-team' },
    spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
    status: { state: SecurityGroupState.READY },
    ...overrides,
  }) as SecurityGroup;

const renderCard = (securityGroup: SecurityGroup) =>
  renderWithProviders(
    <SecurityGroupCard securityGroup={securityGroup} virtualNetworksById={networks} />,
  );

describe('SecurityGroupCard', () => {
  it('renders the group name and its details', () => {
    renderCard(makeGroup());

    expect(screen.getByText('sg-web')).toBeInTheDocument();
    expect(screen.getByText('web-team')).toBeInTheDocument();
    expect(screen.getByText('app-net')).toBeInTheDocument();
  });

  it('marks an auto-created group with an Auto label next to the name', async () => {
    const user = userEvent.setup();
    renderCard(
      makeGroup({
        metadata: {
          name: 'auto-sg',
          labels: {
            'osac.openshift.io/auto-created-for': 'vm-1',
            'osac.openshift.io/auto-created-kind': 'compute_instance',
          },
        },
      }),
    );

    expect(screen.getByText('Auto')).toBeInTheDocument();

    await user.hover(screen.getByText('Auto'));
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Created automatically for virtual machine vm-1. It is deleted with it.',
    );
  });

  it('shows no origin label for ordinary and system-managed groups', () => {
    renderCard(makeGroup());
    renderCard(
      makeGroup({
        id: 'sg-default',
        metadata: { name: 'sg-default', labels: { 'osac.openshift.io/default': 'true' } },
      }),
    );

    expect(screen.queryByText('Auto')).not.toBeInTheDocument();
    expect(screen.queryByText('System managed')).not.toBeInTheDocument();
  });
});
