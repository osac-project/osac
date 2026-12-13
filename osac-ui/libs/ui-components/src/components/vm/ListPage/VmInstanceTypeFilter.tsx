import { useMemo } from 'react';

import { InstanceType } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface VmInstanceTypeFilterProps {
  instanceTypes?: InstanceType[];
  isLoading: boolean;
  loadError?: unknown;
  selected: string[];
  onToggle: (instanceTypeId: string) => void;
  onClear: () => void;
}

const VmInstanceTypeFilter = ({
  selected,
  instanceTypes,
  isLoading,
  loadError,
  onToggle,
  onClear,
}: VmInstanceTypeFilterProps) => {
  const { t } = useTranslation();

  const instanceTypeOptions = useMemo(() => {
    const names = instanceTypes
      ?.map((instanceType) => instanceType.metadata?.name?.trim())
      .filter((name): name is string => name !== undefined);

    return [...new Set(names)]
      .sort((left, right) => left.localeCompare(right))
      .map((value) => ({ value, label: value }));
  }, [instanceTypes]);

  return (
    <MultiSelectFilter
      label={t('Instance type')}
      options={instanceTypeOptions}
      selected={selected}
      onToggle={onToggle}
      onClear={onClear}
      isLoading={isLoading}
      error={loadError || (!instanceTypes?.length ? '' : undefined)}
      errorTitle={loadError ? t('Unable to load instance types') : t('No instance types available')}
    />
  );
};

export default VmInstanceTypeFilter;
