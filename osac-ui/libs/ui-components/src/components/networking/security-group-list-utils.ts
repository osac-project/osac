import type { SecurityGroup } from '@osac/types';

import { withVirtualNetworkFilter } from './virtual-network-list-utils';

export const SECURITY_GROUPS_LIST_PATH = '/networking/security-groups';
export const SECURITY_GROUPS_CREATE_PATH = `${SECURITY_GROUPS_LIST_PATH}/create`;

export const securityGroupDetailsPath = (id: string) =>
  `${SECURITY_GROUPS_LIST_PATH}/${encodeURIComponent(id)}`;

/** The security group list filtered by virtual network, used by the virtual network counters. */
export const securityGroupsListPath = (virtualNetworkId?: string): string =>
  withVirtualNetworkFilter(SECURITY_GROUPS_LIST_PATH, virtualNetworkId);

/** Keeps the selected virtual-network filter when creating from the filtered list. */
export const securityGroupsCreatePath = (virtualNetworkId?: string): string =>
  withVirtualNetworkFilter(SECURITY_GROUPS_CREATE_PATH, virtualNetworkId);

export const uniqueVirtualNetworkIds = (securityGroups: SecurityGroup[]): string[] => [
  ...new Set(
    securityGroups
      .map((group) => group.spec?.virtualNetwork?.id)
      .filter((id): id is string => Boolean(id)),
  ),
];
