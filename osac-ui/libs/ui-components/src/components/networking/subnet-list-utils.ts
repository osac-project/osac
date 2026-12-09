import { withVirtualNetworkFilter } from './virtual-network-list-utils';

export const SUBNETS_LIST_PATH = '/networking/subnets';
export const SUBNETS_CREATE_PATH = `${SUBNETS_LIST_PATH}/create`;

export const virtualNetworkDetailsPath = (id: string): string =>
  `/networking/virtual-networks/${encodeURIComponent(id)}`;

/** The subnet list filtered by virtual network, used by the virtual network counters. */
export const subnetsListPath = (virtualNetworkId?: string): string =>
  withVirtualNetworkFilter(SUBNETS_LIST_PATH, virtualNetworkId);

/** Where Create and Cancel return: the network the create started from, or the list. */
export const subnetReturnPath = (virtualNetworkId?: string): string =>
  virtualNetworkId ? virtualNetworkDetailsPath(virtualNetworkId) : SUBNETS_LIST_PATH;
