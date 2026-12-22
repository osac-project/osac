import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  STATE_FILTER_VALUES,
  type VirtualNetworkStateFilterValue,
  getVirtualNetworkStateFilterLabels,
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
  const stateLabels = useMemo(() => getVirtualNetworkStateFilterLabels(t), [t]);

  const stateOptions = STATE_FILTER_VALUES.map((value) => ({
    value,
    label: stateLabels[value],
  }));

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
