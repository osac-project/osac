import { useClusterPages } from '../pages/clusters/clusterPages';
import { GridFleetSkeleton } from '../pages/grid/GridFleetSkeleton';
import { GridPage } from '../pages/grid/GridPage';
import { useGridInventory } from '../pages/grid/useGridInventory';
import { useModelList } from '../pages/models/useModels';
import { PluginConfigProvider } from './PluginConfigProvider';

const Overview = ({ models }: { models?: ReturnType<typeof useModelList> }) => {
  const { listPath } = useClusterPages();
  const map = useGridInventory();

  return (
    <PluginConfigProvider>
      <GridPage
        title="Overview"
        map={map}
        models={models}
        loadingContent={<GridFleetSkeleton />}
        nextPage={{ to: listPath, label: 'View Grid clusters' }}
      />
    </PluginConfigProvider>
  );
};

export const OverviewPage = () => <Overview models={useModelList()} />;

export const ClusterOverviewPage = () => <Overview />;
