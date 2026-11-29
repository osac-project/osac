import { describe, expect, it } from 'vitest';

import type { VirtualNetwork } from '@osac/types';

import { virtualNetworkOptionLabel } from './virtual-network-option-label';
import { isTenantDefaultVirtualNetwork } from './virtual-network-readiness';

const network = (metadata: { project?: string; labels?: Record<string, string> }): VirtualNetwork =>
  ({ id: 'vn-1', metadata }) as unknown as VirtualNetwork;

describe('isTenantDefaultVirtualNetwork', () => {
  it('requires the default label in the tenant default project', () => {
    expect(
      isTenantDefaultVirtualNetwork(
        network({ project: '', labels: { 'osac.openshift.io/default': 'true' } }),
      ),
    ).toBe(true);
    expect(
      isTenantDefaultVirtualNetwork(
        network({ project: 'web-team', labels: { 'osac.openshift.io/default': 'true' } }),
      ),
    ).toBe(false);
    expect(isTenantDefaultVirtualNetwork(network({ project: '', labels: {} }))).toBe(false);
    expect(isTenantDefaultVirtualNetwork(undefined)).toBe(false);
  });
});

describe('virtualNetworkOptionLabel', () => {
  it('shows the name and the IPv4 CIDR', () => {
    expect(
      virtualNetworkOptionLabel({
        id: 'vn-1',
        metadata: { name: 'app-net' },
        spec: { ipv4Cidr: '10.20.0.0/16' },
      }),
    ).toBe('app-net (10.20.0.0/16)');
  });

  it('falls back to the id and omits a missing CIDR', () => {
    expect(virtualNetworkOptionLabel({ id: 'vn-1', metadata: {}, spec: {} })).toBe('vn-1');
    expect(virtualNetworkOptionLabel({ id: 'vn-1', metadata: { name: 'app-net' }, spec: {} })).toBe(
      'app-net',
    );
  });
});
