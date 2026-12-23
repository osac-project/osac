// eslint-disable-next-line no-restricted-imports -- this RPC hook pages all results through one query
import { useQuery } from '@tanstack/react-query';

import { ProviderRateCardItems } from '@osac/types/private';

import { useApiFetch } from '../api-context';
import { fetchAllListPages } from '../list-pagination';
import { apiQueryKey } from '../types';

const LIST_PAGE_SIZE = 100;

export interface UseProviderRateCardItemsOptions {
  tenantId?: string;
  enabled?: boolean;
}

// Service and currency are not sent: the page filters the full list client-side so its option lists stay stable.
export const useProviderRateCardItems = (options: UseProviderRateCardItemsOptions = {}) => {
  const { tenantId, enabled = true } = options;
  const client = useApiFetch(ProviderRateCardItems);

  return useQuery({
    queryKey: apiQueryKey('v1/private/billing/provider_rate_card_items', undefined, {
      tenantId,
    }),
    queryFn: async ({ signal }) => {
      const response = await fetchAllListPages((offset) =>
        client.list(
          {
            limit: LIST_PAGE_SIZE,
            offset,
            ...(tenantId ? { tenantId } : {}),
          },
          { signal },
        ),
      );

      return response.items;
    },
    enabled,
    refetchInterval: false,
  });
};
