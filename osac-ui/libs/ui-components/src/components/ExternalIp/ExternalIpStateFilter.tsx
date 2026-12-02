import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { type ExternalIpStateFilterValue, stateFilterValues } from './utils';

interface ExternalIpStateFilterProps {
  stateFilters: ExternalIpStateFilterValue[];
  onToggle: (value: ExternalIpStateFilterValue) => void;
  onClear: () => void;
}

const ExternalIpStateFilter = ({ stateFilters, onToggle, onClear }: ExternalIpStateFilterProps) => {
  const { t } = useTranslation();

  const stateOptions: FilterOption<stateFilterValues>[] = [
    { value: 'pending', label: t('Provisioning') },
    { value: 'allocated', label: t('Allocated') },
    { value: 'inuse', label: t('In use') },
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

export default ExternalIpStateFilter;
