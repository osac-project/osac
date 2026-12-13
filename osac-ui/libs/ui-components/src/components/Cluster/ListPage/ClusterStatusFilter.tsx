import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  CLUSTER_STATUS_FILTER_VALUES,
  type ClusterStatusFilterValues,
  clusterStatusFilterLabel,
} from './clusterDisplay';

interface ClusterStatusFilterProps {
  selected: ClusterStatusFilterValues[];
  onToggle: (value: ClusterStatusFilterValues) => void;
  onClear: () => void;
}

const ClusterStatusFilter = ({ selected, onToggle, onClear }: ClusterStatusFilterProps) => {
  const { t } = useTranslation();

  const statusOptions = CLUSTER_STATUS_FILTER_VALUES.map((value) => ({
    value,
    label: clusterStatusFilterLabel(value, t),
  }));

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
