import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { useTranslation } from '../../../../hooks/useTranslation';
import {
  BARE_METAL_POWER_STATE_FILTERS,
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

  const powerStateOptions = BARE_METAL_POWER_STATE_FILTERS.map((value) => ({
    value,
    label: bareMetalPowerStateFilterLabel(value, t),
  }));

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
