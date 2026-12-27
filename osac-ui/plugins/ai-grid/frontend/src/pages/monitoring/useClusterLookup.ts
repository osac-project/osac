import { useMemo } from 'react';
import { useClusterList } from '../clusters/useClusters';
import type { ClusterLookup } from './clusterDetails';

export const useClusterLookup = (enabled: boolean): ClusterLookup => {
  const { data, loaded, error, refresh, updatedAt } = useClusterList(enabled);
  const hasInventory = updatedAt !== undefined;
  const clusters = useMemo(() => {
    if (!hasInventory) return undefined;
    const claims = new Map<string, Record<string, string>>();
    const seen = new Set<string>();
    for (const cluster of data) {
      if (seen.has(cluster.name)) claims.delete(cluster.name);
      else claims.set(cluster.name, cluster.registration?.monitoringClaims ?? cluster.monitoringClaims ?? {});
      seen.add(cluster.name);
    }
    return claims;
  }, [data, hasInventory]);
  return { clusters, loaded, error, refresh };
};
