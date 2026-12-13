import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  EXTERNAL_IP_STATE_FILTER_TO_ENUM,
  type ExternalIpStateFilterValue,
  STATE_FILTER_VALUES,
  getExternalIpStateFilterLabels,
} from './utils';

interface ExternalIpStateFilterProps {
  stateFilters: ExternalIpStateFilterValue[];
  onToggle: (value: ExternalIpStateFilterValue) => void;
  onClear: () => void;
}

const ExternalIpStateFilter = ({ stateFilters, onToggle, onClear }: ExternalIpStateFilterProps) => {
  const { t } = useTranslation();
  const stateLabels = useMemo(() => getExternalIpStateFilterLabels(t), [t]);

  const stateOptions = STATE_FILTER_VALUES.map((value) => ({
    value,
    label: stateLabels[EXTERNAL_IP_STATE_FILTER_TO_ENUM[value]],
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

export default ExternalIpStateFilter;
