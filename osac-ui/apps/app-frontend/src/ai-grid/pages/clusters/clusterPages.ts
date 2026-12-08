import { createContext, useContext } from 'react';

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

export const clusterDetailsPath = (listPath: string, name: string) =>
  `${listPath}/${encodeURIComponent(name)}`;
