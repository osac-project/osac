import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { type ExternalIpPoolStateFilterValue, stateFilterValues } from './utils';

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

  const stateOptions: FilterOption<stateFilterValues>[] = [
    { value: 'pending', label: t('Provisioning') },
    { value: 'ready', label: t('Ready') },
    { value: 'failed', label: t('Failed') },
    { value: 'deleting', label: t('Deleting') },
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

export default ExternalIpPoolStateFilter;
