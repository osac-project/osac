// eslint-disable-next-line no-restricted-imports -- this RPC hook pages all results through one query
import { useQuery } from '@tanstack/react-query';

import { ProviderRateCardItems } from '@osac/types/private';

import { useApiFetch } from '../api-context';
import { fetchAllListPages } from '../list-pagination';
import { apiQueryKey } from '../types';

const LIST_PAGE_SIZE = 100;

export type ProviderRateService = 'compute_instance' | 'cluster';

export interface UseProviderRateCardItemsOptions {
  service: ProviderRateService;
  currencyCode: string;
  tenantId?: string;
}

const canonicalCurrencyCode = (currencyCode: string) =>
  /^[A-Za-z]{3}$/.test(currencyCode) ? currencyCode.toUpperCase() : currencyCode;

export const useProviderRateCardItems = ({
  service,
  currencyCode,
  tenantId,
}: UseProviderRateCardItemsOptions) => {
  const client = useApiFetch(ProviderRateCardItems);
  const requestCurrencyCode = canonicalCurrencyCode(currencyCode);

  return useQuery({
    queryKey: apiQueryKey('v1/private/billing/provider_rate_card_items', undefined, {
      service,
      currencyCode: requestCurrencyCode,
      tenantId,
    }),
    queryFn: async ({ signal }) => {
      const response = await fetchAllListPages((offset) =>
        client.list(
          {
            limit: LIST_PAGE_SIZE,
            offset,
            service,
            currencyCode: requestCurrencyCode,
            ...(tenantId ? { tenantId } : {}),
          },
          { signal },
        ),
      );

      return response.items;
    },
    enabled: currencyCode.trim() !== '',
    refetchInterval: false,
  });
};
