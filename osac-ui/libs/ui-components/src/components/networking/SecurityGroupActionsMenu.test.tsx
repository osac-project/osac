import { screen } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type SecurityGroup, SecurityGroupState } from '@osac/types';

import SecurityGroupActionsMenu from './SecurityGroupActionsMenu';
import { renderWithProviders } from '../../test-utils/TestProviders';

const securityGroup = (overrides: Record<string, unknown> = {}): SecurityGroup =>
  ({
    id: 'sg-1',
    metadata: { name: 'sg-web' },
    spec: { virtualNetwork: { id: 'vn-1' }, ingress: [], egress: [] },
    status: { state: SecurityGroupState.READY },
    ...overrides,
  }) as unknown as SecurityGroup;

const renderMenu = (group: SecurityGroup) =>
  renderWithProviders(<SecurityGroupActionsMenu securityGroup={group} />, {
    routerEntries: ['/networking/security-groups'],
  });

const openMenu = async (user: ReturnType<typeof renderMenu>['user']) => {
  await user.click(screen.getByRole('button', { name: /Actions for sg-web/ }));
};

describe('SecurityGroupActionsMenu', () => {
  it('disables Delete for a system-managed group with a default-group deletion tooltip', async () => {
    const { user } = renderMenu(
      securityGroup({
        metadata: { name: 'sg-web', labels: { 'osac.openshift.io/default': 'true' } },
      }),
    );

    await openMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteItem);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'The default security group cannot be deleted.',
    );
  });

  it('disables Delete for an auto-created group with a deletion explanation', async () => {
    const { user } = renderMenu(
      securityGroup({
        metadata: {
          name: 'sg-web',
          creator: 'system',
          labels: {
            'osac.openshift.io/auto-created': 'true',
            'osac.openshift.io/auto-created-for': 'vm-1',
          },
        },
      }),
    );

    await openMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).toHaveAttribute('aria-disabled', 'true');

    await user.hover(deleteItem);
    expect(await screen.findByRole('tooltip')).toHaveTextContent(
      'Automatic security groups cannot be deleted.',
    );
  });

  it('leaves Delete enabled for an ordinary group', async () => {
    const { user } = renderMenu(securityGroup());

    await openMenu(user);

    const deleteItem = await screen.findByRole('menuitem', { name: /Delete/ });
    expect(deleteItem).not.toHaveAttribute('aria-disabled', 'true');
  });
});
