import type { TFunction } from 'i18next';

import { type VirtualNetwork, VirtualNetworkState } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

export const getVirtualNetworkName = (virtualNetwork: VirtualNetwork) =>
  virtualNetwork.metadata?.name ?? virtualNetwork.id;

export const STATE_FILTER_PARAM = 'state';

/** URL parameter shared by the networking lists to filter by virtual network. */
export const VIRTUAL_NETWORK_FILTER_PARAM = 'virtualNetwork';

/** Appends the `?virtualNetwork=` filter used by the counters and list filters. */
export const withVirtualNetworkFilter = (path: string, virtualNetworkId?: string): string =>
  virtualNetworkId
    ? `${path}?${VIRTUAL_NETWORK_FILTER_PARAM}=${encodeURIComponent(virtualNetworkId)}`
    : path;

type NetworkingFilterShape = {
  metadata: { name: string };
  spec: { virtualNetwork: { id: string } };
};

/**
 * The predicate shared by the networking lists: project scope, name search and
 * virtual-network scope. Subnets and security groups have the same shape here.
 */
export const buildNetworkingListFilter = <T>(
  projectFilter: CelFilter<T> | undefined,
  search: string,
  virtualNetworks: string[],
): CelFilter<T> | undefined =>
  cel<NetworkingFilterShape>((b) =>
    b.and(
      projectFilter as CelFilter<NetworkingFilterShape> | undefined,
      search ? b.field('metadata.name').contains(search) : undefined,
      virtualNetworks.length ? b.field('spec.virtualNetwork.id').isIn(virtualNetworks) : undefined,
    ),
  ) as CelFilter<T> | undefined;

export const STATE_FILTER_VALUES = ['ready', 'provisioning', 'failed', 'unknown'] as const;

export type VirtualNetworkStateFilterValue = (typeof STATE_FILTER_VALUES)[number];

export const isVirtualNetworkStateFilterValue = (
  value: string,
): value is VirtualNetworkStateFilterValue =>
  STATE_FILTER_VALUES.includes(value as VirtualNetworkStateFilterValue);

export const VIRTUAL_NETWORK_STATE_FILTER_TO_ENUM: Record<
  VirtualNetworkStateFilterValue,
  VirtualNetworkState
> = {
  ready: VirtualNetworkState.READY,
  provisioning: VirtualNetworkState.PENDING,
  failed: VirtualNetworkState.FAILED,
  unknown: VirtualNetworkState.UNSPECIFIED,
};

export const getVirtualNetworkStateFilterLabels = (
  t: TFunction,
): Record<VirtualNetworkStateFilterValue, string> => ({
  ready: t('Ready'),
  provisioning: t('Provisioning'),
  failed: t('Failed'),
  unknown: t('Unknown'),
});

const searchFilter = (search: string): CelFilter<VirtualNetwork> =>
  cel<VirtualNetwork>((b) =>
    b.or(b.field('metadata.name').contains(search), b.field('spec.ipv4Cidr').contains(search)),
  ) as CelFilter<VirtualNetwork>;

export const buildVirtualNetworkListFilter = (
  projectFilter: CelFilter<VirtualNetwork> | undefined,
  stateFilters: VirtualNetworkState[],
  search: string,
): CelFilter<VirtualNetwork> | undefined =>
  cel<VirtualNetwork>((b) =>
    b.and(
      projectFilter,
      stateFilters.length > 0 ? b.field('status.state').isIn(stateFilters) : undefined,
      search ? searchFilter(search) : undefined,
    ),
  );
