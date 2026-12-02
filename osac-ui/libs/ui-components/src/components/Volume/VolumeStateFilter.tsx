import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  STATE_FILTER_VALUES,
  VOLUME_STATE_FILTER_TO_ENUM,
  type VolumeStateFilterValue,
  getVolumeStatusMap,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface VolumeStateFilterProps {
  stateFilters: VolumeStateFilterValue[];
  onToggle: (value: VolumeStateFilterValue) => void;
  onClear: () => void;
}

const VolumeStateFilter = ({ stateFilters, onToggle, onClear }: VolumeStateFilterProps) => {
  const { t } = useTranslation();
  const volumeStatusMap = useMemo(() => getVolumeStatusMap(t), [t]);

  const stateOptions = STATE_FILTER_VALUES.map((value) => ({
    value,
    label: volumeStatusMap[VOLUME_STATE_FILTER_TO_ENUM[value]].text,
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

export default VolumeStateFilter;
