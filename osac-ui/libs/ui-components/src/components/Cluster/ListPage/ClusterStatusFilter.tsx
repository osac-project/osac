import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { ClusterStatusFilterValues, clusterStatusFilterLabel } from './clusterDisplay';

interface ClusterStatusFilterProps {
  selected: ClusterStatusFilterValues[];
  onToggle: (value: ClusterStatusFilterValues) => void;
  onClear: () => void;
}

const ClusterStatusFilter = ({ selected, onToggle, onClear }: ClusterStatusFilterProps) => {
  const { t } = useTranslation();

  const statusOptions: FilterOption<ClusterStatusFilterValues>[] = [
    { value: 'progressing', label: clusterStatusFilterLabel('progressing', t) },
    { value: 'ready', label: clusterStatusFilterLabel('ready', t) },
    { value: 'failed', label: clusterStatusFilterLabel('failed', t) },
    { value: 'deleting', label: clusterStatusFilterLabel('deleting', t) },
    { value: 'delete-failed', label: clusterStatusFilterLabel('delete-failed', t) },
  ];

  return (
    <MultiSelectFilter
      label={t('Status')}
      options={statusOptions}
      selected={selected}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default ClusterStatusFilter;
