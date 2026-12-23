import { type NetworkClass, NetworkClassState, NetworkClasses } from '@osac/types/private';

import { useListResource } from '../use-resource';

/**
 * A deployment has exactly one NetworkClass, created by the installer, so the
 * shared read fetches the first page and takes the only item.
 */
export const useNetworkClass = () => {
  const { data, isLoading, isPlaceholderData, error } = useListResource(NetworkClasses);
  const items = data?.items ?? [];
  const networkClass: NetworkClass | undefined = items.length > 0 ? items[0] : undefined;

  return {
    networkClass,
    isLoading: isLoading || isPlaceholderData,
    error,
  };
};

export const networkClassIsReady = (networkClass?: NetworkClass): boolean =>
  networkClass?.status?.state === NetworkClassState.READY;
