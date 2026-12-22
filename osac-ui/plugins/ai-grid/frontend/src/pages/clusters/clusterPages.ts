import { createContext, useContext } from 'react';
import { clusterId, type ClusterView } from './clusterView';

type ClusterPages = {
  listPath: string;
  title: string;
  showSkeleton?: boolean;
};

export const ClusterPagesContext = createContext<ClusterPages>({
  listPath: '/clusters',
  title: 'Clusters',
});

export const useClusterPages = () => useContext(ClusterPagesContext);

export const clusterDetailsPath = (listPath: string, name: string) => `${listPath}/${encodeURIComponent(name)}`;

export const clusterDetailsLink = (listPath: string, cluster: Pick<ClusterView, 'name' | 'registration'>) => ({
  to: clusterDetailsPath(listPath, clusterId(cluster)),
  state: cluster.registration ? { registrationId: cluster.registration.id } : undefined,
});
