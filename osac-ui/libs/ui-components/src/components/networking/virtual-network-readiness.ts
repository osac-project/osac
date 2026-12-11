import type { VirtualNetwork } from '@osac/types';

import { isDefaultNetworkingResource } from '../../api/v1/networking';

/**
 * Tenant defaults live in the tenant's default project (`""`), so a default
 * network of another project is not the tenant-wide default.
 */
export const isTenantDefaultVirtualNetwork = (network?: VirtualNetwork): boolean =>
  isDefaultNetworkingResource(network) && (network?.metadata?.project ?? '') === '';
