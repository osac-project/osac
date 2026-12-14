import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import {
  type IdentityProviderPhaseFilterValue,
  PHASE_FILTER_VALUES,
  identityProviderPhaseFilterLabel,
} from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface IdentityProviderPhaseFilterProps {
  phaseFilters: IdentityProviderPhaseFilterValue[];
  onToggle: (value: IdentityProviderPhaseFilterValue) => void;
  clearPhaseFilters: () => void;
}

const IdentityProviderPhaseFilter = ({
  phaseFilters,
  onToggle,
  clearPhaseFilters,
}: IdentityProviderPhaseFilterProps) => {
  const { t } = useTranslation();

  const phaseOptions = PHASE_FILTER_VALUES.map((value) => ({
    value,
    label: identityProviderPhaseFilterLabel(value, t),
  }));

  return (
    <MultiSelectFilter
      label={t('State')}
      options={phaseOptions}
      selected={phaseFilters}
      onToggle={onToggle}
      onClear={clearPhaseFilters}
    />
  );
};

export default IdentityProviderPhaseFilter;
