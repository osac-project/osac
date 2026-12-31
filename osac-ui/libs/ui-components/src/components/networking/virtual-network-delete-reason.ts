import type { TFunction } from 'i18next';

import { type VirtualNetwork, VirtualNetworkState } from '@osac/types';

import { isDefaultNetworkingResource } from './networking';
import { defaultResourceDeleteReason } from '../../utils/networking';

export interface VirtualNetworkDependents {
  subnetCount: number;
  securityGroupCount: number;
  hasNatGateway: boolean;
}

export interface VirtualNetworkDeleteGuard {
  canDelete: boolean;
  disabledReason?: string;
}

/**
 * The guards the UI can decide locally. The counts come from the loaded subnet,
 * security-group and NAT gateway joins; the server still guards the delete.
 */
export const virtualNetworkDeleteGuard = (
  t: TFunction,
  virtualNetwork: VirtualNetwork,
  dependents: VirtualNetworkDependents,
): VirtualNetworkDeleteGuard => {
  if (isDefaultNetworkingResource(virtualNetwork)) {
    return { canDelete: false, disabledReason: defaultResourceDeleteReason(t) };
  }
  if (dependents.subnetCount > 0 || dependents.securityGroupCount > 0 || dependents.hasNatGateway) {
    return {
      canDelete: false,
      disabledReason: t(
        'Delete is unavailable while this virtual network has a NAT gateway, subnet, or security groups.',
      ),
    };
  }
  if (virtualNetwork.status?.state === VirtualNetworkState.DELETING) {
    return { canDelete: false, disabledReason: t('This virtual network is being deleted.') };
  }
  return { canDelete: true };
};
