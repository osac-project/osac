import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  VM_POWER_STATE_FILTERS,
  type VmPowerStateFilter,
  vmPowerStateFilterLabel,
} from './vm-list-filter';

interface VmPowerStateFilterProps {
  selected: VmPowerStateFilter[];
  onToggle: (value: VmPowerStateFilter) => void;
  onClear: () => void;
}

const VmPowerStateFilter = ({ selected, onToggle, onClear }: VmPowerStateFilterProps) => {
  const { t } = useTranslation();

  const stateOptions = VM_POWER_STATE_FILTERS.map((option) => ({
    value: option,
    label: vmPowerStateFilterLabel(option, t),
  }));

  return (
    <MultiSelectFilter
      label={t('State')}
      options={stateOptions}
      selected={selected}
      onToggle={onToggle}
      onClear={onClear}
    />
  );
};

export default VmPowerStateFilter;
