import { useMemo } from 'react';
import { uniqueClustersByName } from '../clusters/clusterView';
import { useClusterList } from '../clusters/useClusters';

export const useGridInventory = () => {
  const { data, loaded, error, updatedAt, refresh } = useClusterList();
  // None until both answers are in (updatedAt); after that a failed reload keeps the last ones.
  const read = updatedAt !== undefined;
  const clusters = useMemo(
    () => (read ? data.filter((c) => c.aiGridEnabled).sort((a, b) => a.name.localeCompare(b.name)) : undefined),
    [data, read],
  );
  const clustersByName = useMemo(() => uniqueClustersByName(data), [data]);
  return { clusters, clustersByName, loaded, error, updatedAt, refresh };
};
