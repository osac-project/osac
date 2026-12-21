import { useMemo } from 'react';

import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  TENANT_SETUP_FILTER_VALUES,
  type TenantSetupFilterValue,
  getTenantSetupLabels,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface TenantSetupFilterProps {
  setupFilters: TenantSetupFilterValue[];
  onToggle: (value: TenantSetupFilterValue) => void;
  onClear: () => void;
  showBillingOption: boolean;
  isBillingOptionDisabled: boolean;
}

const TenantSetupFilter = ({
  setupFilters,
  onToggle,
  onClear,
  showBillingOption,
  isBillingOptionDisabled,
}: TenantSetupFilterProps) => {
  const { t } = useTranslation();
  const setupLabels = useMemo(() => getTenantSetupLabels(t), [t]);
  const options = showBillingOption
    ? TENANT_SETUP_FILTER_VALUES
    : TENANT_SETUP_FILTER_VALUES.filter((value) => value !== 'needs-billing');
  const setupOptions = options.map((value) => ({
    value,
    label: setupLabels[value],
    ...(value === 'needs-billing' && isBillingOptionDisabled ? { isDisabled: true } : {}),
  }));

  return (
    <MultiSelectFilter
      label={t('Setup')}
      options={setupOptions}
      selected={setupFilters}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default TenantSetupFilter;
