import { describe, expect, it } from 'vitest';

import { buildNatGatewayListFilter } from './nat-gateway-list-utils';
import { cel } from '../../api/cel';

describe('buildNatGatewayListFilter', () => {
  it('emits no filter without any criteria', () => {
    expect(buildNatGatewayListFilter(undefined, '', [])).toBeUndefined();
  });

  it('filters by name', () => {
    expect(buildNatGatewayListFilter(undefined, 'edge', [])).toBe(
      'this.metadata.name.contains("edge")',
    );
  });

  it('filters by virtual network id', () => {
    expect(buildNatGatewayListFilter(undefined, '', ['vn-1'])).toBe(
      'this.spec.virtual_network.id in ["vn-1"]',
    );
  });

  it('combines the project, name and network criteria', () => {
    const projectFilter = cel<{ metadata?: { project: string } }>((builder) =>
      builder.field('metadata.project').isIn(['default']),
    ) as Parameters<typeof buildNatGatewayListFilter>[0];

    expect(buildNatGatewayListFilter(projectFilter, 'edge', ['vn-1', 'vn-2'])).toBe(
      'this.metadata.project in ["default"] && this.metadata.name.contains("edge") && this.spec.virtual_network.id in ["vn-1", "vn-2"]',
    );
  });
});
