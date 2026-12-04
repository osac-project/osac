import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { type IdentityProviderPhaseFilterValue, phaseFilterValues } from './utils';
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

  const phaseOptions: FilterOption<phaseFilterValues>[] = [
    { value: 'ready', label: t('Ready') },
    { value: 'error', label: t('Error') },
    { value: 'unknown', label: t('Unknown') },
  ];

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
