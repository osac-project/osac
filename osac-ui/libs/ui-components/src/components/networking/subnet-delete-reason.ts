import type { TFunction } from 'i18next';

import { type Subnet, SubnetState } from '@osac/types';

import { networkingResourceOrigin } from './networking-resource-origin';
import { defaultResourceDeleteReason } from '../../utils/networking';

export interface SubnetDeleteGuard {
  canDelete: boolean;
  disabledReason?: string;
}

/**
 * The guards the UI can decide locally. Whether a workload uses the subnet is
 * backend knowledge: Delete stays enabled and the server's message is shown in
 * the confirmation dialog when it refuses.
 */
export const subnetDeleteGuard = (t: TFunction, subnet: Subnet): SubnetDeleteGuard => {
  const origin = networkingResourceOrigin(subnet);
  if (origin === 'default') {
    return { canDelete: false, disabledReason: defaultResourceDeleteReason(t) };
  }
  if (origin === 'auto') {
    return { canDelete: false, disabledReason: t('Auto-created subnets cannot be deleted.') };
  }
  if (subnet.status?.state === SubnetState.DELETING) {
    return { canDelete: false, disabledReason: t('This subnet is being deleted.') };
  }
  return { canDelete: true };
};
