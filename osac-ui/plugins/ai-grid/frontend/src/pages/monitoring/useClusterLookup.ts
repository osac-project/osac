import { useClusterList } from '../clusters/useClusters';
import type { ClusterLookup } from './clusterDetails';

export const useClusterLookup = (enabled: boolean): ClusterLookup => {
  const { data, loaded, error, refresh, updatedAt } = useClusterList(enabled);
  const clusters = updatedAt === undefined ? undefined : new Map<string, Record<string, string>>();
  if (clusters) {
    const seen = new Set<string>();
    for (const cluster of data) {
      if (seen.has(cluster.name)) clusters.delete(cluster.name);
      else clusters.set(cluster.name, cluster.registration?.monitoringClaims ?? cluster.monitoringClaims ?? {});
      seen.add(cluster.name);
    }
  }
  return { clusters, loaded, error, refresh };
};
