import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { VirtualNetworkState } from '@osac/types';

import {
  type VirtualNetworkDependents,
  virtualNetworkDeleteGuard,
} from './virtual-network-delete-reason';

const t = ((key: string) => key) as TFunction;

const makeVirtualNetwork = (overrides: Record<string, unknown> = {}) =>
  ({
    id: 'vn-1',
    metadata: { name: 'vn-prod', labels: {}, project: 'ml-project' },
    spec: { ipv4Cidr: '10.0.0.0/16' },
    status: { state: VirtualNetworkState.READY },
    ...overrides,
  }) as never;

const noDependents: VirtualNetworkDependents = {
  subnetCount: 0,
  securityGroupCount: 0,
  hasNatGateway: false,
};

const dependentsReason =
  'Delete is unavailable while this virtual network has a NAT gateway, subnet, or security groups.';

describe('virtualNetworkDeleteGuard', () => {
  it('allows deleting a ready network without dependents', () => {
    expect(virtualNetworkDeleteGuard(t, makeVirtualNetwork(), noDependents)).toEqual({
      canDelete: true,
    });
  });

  it('blocks a system-managed network', () => {
    const virtualNetwork = makeVirtualNetwork({
      metadata: { name: 'default', labels: { 'osac.openshift.io/default': 'true' } },
    });

    expect(virtualNetworkDeleteGuard(t, virtualNetwork, noDependents)).toEqual({
      canDelete: false,
      disabledReason: 'Default networking resources are system-managed and cannot be deleted.',
    });
  });

  it('blocks a network with a subnet', () => {
    expect(
      virtualNetworkDeleteGuard(t, makeVirtualNetwork(), {
        ...noDependents,
        subnetCount: 1,
      }),
    ).toEqual({ canDelete: false, disabledReason: dependentsReason });
  });

  it('blocks a network with a security group', () => {
    expect(
      virtualNetworkDeleteGuard(t, makeVirtualNetwork(), {
        ...noDependents,
        securityGroupCount: 2,
      }),
    ).toEqual({ canDelete: false, disabledReason: dependentsReason });
  });

  it('blocks a network with a NAT gateway', () => {
    expect(
      virtualNetworkDeleteGuard(t, makeVirtualNetwork(), {
        ...noDependents,
        hasNatGateway: true,
      }),
    ).toEqual({ canDelete: false, disabledReason: dependentsReason });
  });

  it('blocks a network that is being deleted', () => {
    expect(
      virtualNetworkDeleteGuard(
        t,
        makeVirtualNetwork({ status: { state: VirtualNetworkState.DELETING } }),
        noDependents,
      ),
    ).toEqual({ canDelete: false, disabledReason: 'This virtual network is being deleted.' });
  });
});
