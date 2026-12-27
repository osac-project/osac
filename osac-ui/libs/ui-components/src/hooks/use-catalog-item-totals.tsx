import {
  BareMetalInstanceCatalogItems,
  ClusterCatalogItems,
  ComputeInstanceCatalogItems,
  ServiceTier,
} from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { buildCatalogListFilter } from '@osac/ui-components/components/catalog/catalog-item-list-filter';
import { useSession } from '@osac/ui-components/hooks/use-session';

export const useCatalogItemTotals = (): {
  error: unknown;
  bmsLoading: boolean;
  clustersLoading: boolean;
  vmsLoading: boolean;
  hasSuccessfulQuery: boolean;
  typeCounts: Partial<Record<ServiceTier, number>>;
} => {
  const { enabledServices, role } = useSession();
  const listFilter = buildCatalogListFilter(
    role === 'tenant-user' ? { published: 'published' } : {},
  );
  const listParams = listFilter ? { filter: listFilter } : {};

  const shouldFetchKind = (kind: ServiceTier) => enabledServices.includes(kind);

  const vmsQuery = useListResource(ComputeInstanceCatalogItems, listParams, {
    enabled: shouldFetchKind(ServiceTier.VMAAS),
  });
  const clustersQuery = useListResource(ClusterCatalogItems, listParams, {
    enabled: shouldFetchKind(ServiceTier.CAAS),
  });
  const bmsQuery = useListResource(BareMetalInstanceCatalogItems, listParams, {
    enabled: shouldFetchKind(ServiceTier.BMAAS),
  });

  const fetchedQueries = [
    { kind: ServiceTier.VMAAS, enabled: shouldFetchKind(ServiceTier.VMAAS), query: vmsQuery },
    { kind: ServiceTier.CAAS, enabled: shouldFetchKind(ServiceTier.CAAS), query: clustersQuery },
    { kind: ServiceTier.BMAAS, enabled: shouldFetchKind(ServiceTier.BMAAS), query: bmsQuery },
  ].filter((entry) => entry.enabled);

  const error = fetchedQueries.find(({ query }) => query.error)?.query.error;

  // A kind that was never fetched (not enabled) reports
  // isLoading: false and error: null, which would otherwise count as a vacuous
  // success below and enable search before the fetched kind actually resolves.
  const hasSuccessfulQuery =
    fetchedQueries.length === 0 ||
    fetchedQueries.some(({ query }) => !query.isLoading && !query.error);

  const totalVmsCount = vmsQuery.error ? undefined : vmsQuery.data?.total;
  const totalBmsCount = bmsQuery.error ? undefined : bmsQuery.data?.total;
  const totalClustersCount = clustersQuery.error ? undefined : clustersQuery.data?.total;

  return {
    error,
    bmsLoading: bmsQuery.isLoading,
    clustersLoading: clustersQuery.isLoading,
    vmsLoading: vmsQuery.isLoading,
    hasSuccessfulQuery,
    typeCounts: {
      [ServiceTier.VMAAS]: totalVmsCount,
      [ServiceTier.CAAS]: totalClustersCount,
      [ServiceTier.BMAAS]: totalBmsCount,
      [ServiceTier.UNSPECIFIED]: 0,
      [ServiceTier.MAAS]: 0,
    },
  };
};
