import { useModelList } from '../models/useModels';
import { GridPage } from './GridPage';
import { useGridInventory } from './useGridInventory';

export const AiGridPage: React.FC = () => {
  const map = useGridInventory();
  const models = useModelList();
  return <GridPage map={map} models={models} nextPage={{ to: '/monitoring', label: 'View monitoring' }} />;
};
