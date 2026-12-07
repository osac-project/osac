// eslint-disable-next-line no-restricted-imports
import { useQuery } from '@tanstack/react-query';

import { CatalogPricingInputs } from '@osac/types/private';

import { useApiFetch } from '../api-context';
import { fetchAllListPages } from '../list-pagination';
import { apiQueryKey } from '../types';

const LIST_PAGE_SIZE = 100;

export interface UseCatalogPricingInputsOptions {
  filter?: string;
  enabled?: boolean;
}

export const useCatalogPricingInputs = (options: UseCatalogPricingInputsOptions = {}) => {
  const client = useApiFetch(CatalogPricingInputs);
  const { filter, enabled = true } = options;

  return useQuery({
    queryKey: apiQueryKey(
      'v1/private/billing/catalog_pricing_inputs',
      undefined,
      filter === undefined ? undefined : { filter },
    ),
    queryFn: async ({ signal }) => {
      const response = await fetchAllListPages((offset) =>
        client.list(
          {
            limit: LIST_PAGE_SIZE,
            offset,
            ...(filter === undefined ? {} : { filter }),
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
