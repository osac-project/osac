import { useMemo } from 'react';

import { BareMetalInstanceType } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface BareMetalInstanceTypeFilterProps {
  selected: string[];
  instanceTypes?: BareMetalInstanceType[];
  isLoading: boolean;
  loadError?: unknown;
  onToggleInstanceType: (instanceType: string) => void;
  onClearInstanceTypes: () => void;
}

const BareMetalInstanceTypeFilter = ({
  selected,
  instanceTypes,
  isLoading,
  loadError,
  onToggleInstanceType,
  onClearInstanceTypes,
}: BareMetalInstanceTypeFilterProps) => {
  const { t } = useTranslation();

  const instanceTypeOptions = useMemo(() => {
    const names = instanceTypes
      ?.map((instanceType) => instanceType.metadata?.name?.trim())
      .filter((name): name is string => name !== undefined);
    const instanceTypeNames = [...new Set(names)].sort((left, right) => left.localeCompare(right));
    return instanceTypeNames.map((name) => ({
      value: name,
      label: name,
    }));
  }, [instanceTypes]);

  return (
    <MultiSelectFilter
      label={t('Instance type')}
      options={instanceTypeOptions}
      selected={selected}
      onToggle={onToggleInstanceType}
      onClear={onClearInstanceTypes}
      isLoading={isLoading}
      error={loadError}
      errorTitle={t('Unable to load instance types')}
    />
  );
};

export default BareMetalInstanceTypeFilter;
