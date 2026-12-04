import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { stateFilterValues } from './utils';
import { useTranslation } from '../../hooks/useTranslation';

interface VolumeStateFilterProps {
  stateFilters: stateFilterValues[];
  onToggle: (value: stateFilterValues) => void;
  onClear: () => void;
}

const VolumeStateFilter = ({ stateFilters, onToggle, onClear }: VolumeStateFilterProps) => {
  const { t } = useTranslation();

  const stateOptions: FilterOption<stateFilterValues>[] = [
    { value: 'creating', label: t('Creating') },
    { value: 'available', label: t('Available') },
    { value: 'failed', label: t('Failed') },
    { value: 'deleting', label: t('Deleting') },
    { value: 'deleted', label: t('Deleted') },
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

export default VolumeStateFilter;
