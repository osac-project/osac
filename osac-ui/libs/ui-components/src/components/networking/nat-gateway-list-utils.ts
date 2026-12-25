import type { NATGateway } from '@osac/types';

import { type CelFilter, cel } from '../../api/cel';

export const NAT_GATEWAYS_LIST_PATH = '/networking/nat-gateways';
export const NAT_GATEWAYS_CREATE_PATH = `${NAT_GATEWAYS_LIST_PATH}/create`;

export const buildNatGatewayListFilter = (
  projectFilter: CelFilter<NATGateway> | undefined,
  search: string,
  virtualNetworks: string[],
): CelFilter<NATGateway> | undefined =>
  cel<NATGateway>((builder) =>
    builder.and(
      projectFilter,
      search ? builder.field('metadata.name').contains(search) : undefined,
      virtualNetworks.length
        ? builder.field('spec.virtualNetwork.id').isIn(virtualNetworks)
        : undefined,
    ),
  );
