import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  STATE_FILTER_VALUES,
  TENANT_STATE_FILTER_TO_ENUM,
  type TenantStateFilterValue,
  getTenantStateLabels,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantStateFilterProps {
  stateFilters: TenantStateFilterValue[];
  onToggle: (value: TenantStateFilterValue) => void;
  onClear: () => void;
}

const TenantStateFilter = ({ stateFilters, onToggle, onClear }: TenantStateFilterProps) => {
  const { t } = useTranslation();
  const stateLabels = useMemo(() => getTenantStateLabels(t), [t]);
  const stateOptions = STATE_FILTER_VALUES.map((value) => ({
    value,
    label: stateLabels[TENANT_STATE_FILTER_TO_ENUM[value]],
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

export default TenantStateFilter;
