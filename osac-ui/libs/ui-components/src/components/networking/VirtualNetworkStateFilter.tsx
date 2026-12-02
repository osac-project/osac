import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  type VirtualNetworkStateFilterValue,
  stateFilterValues,
} from './virtual-network-list-utils';
import { useTranslation } from '../../hooks/useTranslation';

interface VirtualNetworkStateFilterProps {
  stateFilters: VirtualNetworkStateFilterValue[];
  onToggle: (value: VirtualNetworkStateFilterValue) => void;
  onClear: () => void;
}

const VirtualNetworkStateFilter = ({
  stateFilters,
  onToggle,
  onClear,
}: VirtualNetworkStateFilterProps) => {
  const { t } = useTranslation();

  const stateOptions: FilterOption<stateFilterValues>[] = [
    { value: 'ready', label: t('Ready') },
    { value: 'provisioning', label: t('Provisioning') },
    { value: 'failed', label: t('Failed') },
    { value: 'unknown', label: t('Unknown') },
  ];

  return (
    <MultiSelectFilter
      label={t('State')}
      options={stateOptions}
      selected={stateFilters}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default VirtualNetworkStateFilter;
