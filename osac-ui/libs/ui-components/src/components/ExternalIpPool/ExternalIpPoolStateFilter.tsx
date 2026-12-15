import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  EXTERNAL_IP_POOL_STATE_FILTER_TO_ENUM,
  type ExternalIpPoolStateFilterValue,
  STATE_FILTER_VALUES,
  getExternalIpPoolStateLabels,
} from './utils';

interface ExternalIpPoolStateFilterProps {
  stateFilters: ExternalIpPoolStateFilterValue[];
  onToggle: (value: ExternalIpPoolStateFilterValue) => void;
  onClear: () => void;
}

const ExternalIpPoolStateFilter = ({
  stateFilters,
  onToggle,
  onClear,
}: ExternalIpPoolStateFilterProps) => {
  const { t } = useTranslation();
  const stateLabels = useMemo(() => getExternalIpPoolStateLabels(t), [t]);

  const stateOptions = STATE_FILTER_VALUES.map((value) => ({
    value,
    label: stateLabels[EXTERNAL_IP_POOL_STATE_FILTER_TO_ENUM[value]],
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

export default ExternalIpPoolStateFilter;
