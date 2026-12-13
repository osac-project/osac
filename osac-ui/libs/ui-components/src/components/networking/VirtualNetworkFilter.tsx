import { useMemo } from 'react';

import type { VirtualNetwork } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';

import { virtualNetworkOptionLabel } from './virtual-network-option-label';
import { useTranslation } from '../../hooks/useTranslation';

interface VirtualNetworkFilterProps {
  virtualNetworks: readonly VirtualNetwork[];
  selected: string[];
  onToggle: (virtualNetworkId: string) => void;
  onClear: () => void;
  isLoading: boolean;
  loadError?: unknown;
}

const VirtualNetworkFilter = ({
  virtualNetworks,
  selected,
  onToggle,
  onClear,
  isLoading,
  loadError,
}: VirtualNetworkFilterProps) => {
  const { t } = useTranslation();

  const virtualNetworkOptions = useMemo(() => {
    return virtualNetworks.map((network) => ({
      value: network.id,
      label: virtualNetworkOptionLabel(network),
    }));
  }, [virtualNetworks]);

  return (
    <MultiSelectFilter
      label={t('Virtual network')}
      options={virtualNetworkOptions}
      selected={selected}
      onToggle={onToggle}
      onClear={onClear}
      isLoading={isLoading}
      error={loadError}
      errorTitle={t('Unable to load virtual networks')}
    />
  );
};

export default VirtualNetworkFilter;
