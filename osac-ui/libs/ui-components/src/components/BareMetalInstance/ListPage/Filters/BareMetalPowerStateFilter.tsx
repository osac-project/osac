import MultiSelectFilter, {
  FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { useTranslation } from '../../../../hooks/useTranslation';
import {
  type BareMetalPowerStateFilter,
  bareMetalPowerStateFilterLabel,
} from '../../bareMetalInstanceDisplay';

interface BareMetalPowerStateFilterProps {
  selected: BareMetalPowerStateFilter[];
  onTogglePowerState: (powerState: BareMetalPowerStateFilter) => void;
  onClearPowerStates: () => void;
}

const BareMetalPowerStateFilter = ({
  selected,
  onTogglePowerState,
  onClearPowerStates,
}: BareMetalPowerStateFilterProps) => {
  const { t } = useTranslation();

  const powerStateOptions: FilterOption<BareMetalPowerStateFilter>[] = [
    { value: 'running', label: bareMetalPowerStateFilterLabel('running', t) },
    { value: 'stopped', label: bareMetalPowerStateFilterLabel('stopped', t) },
    { value: 'provisioning', label: bareMetalPowerStateFilterLabel('provisioning', t) },
    { value: 'starting', label: bareMetalPowerStateFilterLabel('starting', t) },
    { value: 'failing', label: bareMetalPowerStateFilterLabel('failing', t) },
  ];

  return (
    <MultiSelectFilter
      label={t('Power state')}
      options={powerStateOptions}
      selected={selected}
      onToggle={onTogglePowerState}
      onClear={onClearPowerStates}
    />
  );
};

export default BareMetalPowerStateFilter;
