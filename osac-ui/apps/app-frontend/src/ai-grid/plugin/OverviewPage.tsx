import { PluginConfigProvider } from './PluginConfigProvider';
import { useClusterPages } from '../pages/clusters/clusterPages';
import { GridFleetSkeleton } from '../pages/grid/GridFleetSkeleton';
import { GridPage } from '../pages/grid/GridPage';
import { useGridInventory } from '../pages/grid/useGridInventory';

export const OverviewPage = () => {
  const { listPath } = useClusterPages();
  const map = useGridInventory();

  return (
    <PluginConfigProvider>
      <GridPage
        title="Overview"
        map={map}
        loadingContent={<GridFleetSkeleton />}
        nextPage={{ to: listPath, label: 'View Grid clusters' }}
      />
    </PluginConfigProvider>
  );
};
