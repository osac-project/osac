import { describe, expect, it } from 'vitest';

import { type VirtualNetwork, VirtualNetworkState } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';

import {
  buildNetworkingListFilter,
  buildVirtualNetworkListFilter,
} from './virtual-network-list-utils';

const projectFilter = cel<VirtualNetwork>((b) => b.field('metadata.project').isIn(['ml-project']));

describe('buildVirtualNetworkListFilter', () => {
  it('returns undefined when no filters are applied', () => {
    expect(buildVirtualNetworkListFilter(undefined, [], '')).toBeUndefined();
  });

  it('builds a project filter', () => {
    expect(buildVirtualNetworkListFilter(projectFilter, [], '')).toBe(
      'this.metadata.project in ["ml-project"]',
    );
  });

  it('builds a state filter', () => {
    expect(buildVirtualNetworkListFilter(undefined, [VirtualNetworkState.READY], '')).toBe(
      'this.status.state in [2]',
    );
  });

  it('searches by name or CIDR', () => {
    expect(buildVirtualNetworkListFilter(undefined, [], 'prod')).toBe(
      '(this.metadata.name.contains("prod") || this.spec.ipv4_cidr.contains("prod"))',
    );
  });

  it('combines project, state and search filters', () => {
    expect(buildVirtualNetworkListFilter(projectFilter, [VirtualNetworkState.PENDING], 'vn')).toBe(
      'this.metadata.project in ["ml-project"] && this.status.state in [1] && ' +
        '(this.metadata.name.contains("vn") || this.spec.ipv4_cidr.contains("vn"))',
    );
  });
});

describe('buildNetworkingListFilter', () => {
  it('emits no filter without any criteria', () => {
    expect(buildNetworkingListFilter(undefined, '', [])).toBeUndefined();
  });

  it('filters by name', () => {
    expect(buildNetworkingListFilter(undefined, 'web', [])).toBe(
      'this.metadata.name.contains("web")',
    );
  });

  it('filters by virtual network id', () => {
    expect(buildNetworkingListFilter(undefined, '', ['vn-1'])).toBe(
      'this.spec.virtual_network.id in ["vn-1"]',
    );
  });

  it('combines the project, name and network criteria', () => {
    const projectFilter = cel<{ metadata: { project: string } }>((builder) =>
      builder.field('metadata.project').isIn(['web-team']),
    ) as Parameters<typeof buildNetworkingListFilter>[0];

    expect(buildNetworkingListFilter(projectFilter, 'web', ['vn-1'])).toBe(
      'this.metadata.project in ["web-team"] && this.metadata.name.contains("web") && this.spec.virtual_network.id in ["vn-1"]',
    );
  });

  it('escapes quotes in the network id', () => {
    expect(buildNetworkingListFilter(undefined, '', ['vn"1'])).toBe(
      'this.spec.virtual_network.id in ["vn\\"1"]',
    );
  });
});
