import { useClusterPages } from '../pages/clusters/clusterPages';
import { GridFleetSkeleton } from '../pages/grid/GridFleetSkeleton';
import { GridPage } from '../pages/grid/GridPage';
import { useGridInventory } from '../pages/grid/useGridInventory';
import { useModelList } from '../pages/models/useModels';

export const OverviewPage = () => {
  const models = useModelList();
  const { listPath } = useClusterPages();
  const map = useGridInventory();

  return (
    <GridPage
      title="Overview"
      map={map}
      models={models}
      loadingContent={<GridFleetSkeleton />}
      nextPage={{ to: listPath, label: 'View Grid clusters' }}
    />
  );
};
