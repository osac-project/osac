import { useMemo } from 'react';

import { ClusterVersion, ClusterVersionReference } from '@osac/types';
import { formatClusterCatalogVersionLabel } from '@osac/ui-components/components/catalog/clusterCatalogItemResourceDisplay';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface ClusterVersionFilterProps {
  clusterVersions: ClusterVersion[];
  selected: string[];
  onClear: () => void;
  onToggle: (value: string) => void;
  isLoading: boolean;
  loadError?: unknown;
}

const ClusterVersionFilter = ({
  clusterVersions = [],
  selected,
  onClear,
  onToggle,
  isLoading,
  loadError,
}: ClusterVersionFilterProps) => {
  const { t } = useTranslation();

  const versionFilterOptions = useMemo(() => {
    const options = clusterVersions.reduce<{ value: string; label: string; invalid?: boolean }[]>(
      (acc, version) => {
        const name = version.metadata?.name?.trim();
        if (!name) {
          return acc;
        }

        const reference = {
          id: version.id,
          name,
          project: version.metadata?.project,
        } as ClusterVersionReference;

        const label = formatClusterCatalogVersionLabel(version, reference);
        if (label && label !== '—') {
          acc.push({ value: name, label });
        }
        return acc;
      },
      [],
    );

    return options.sort((a, b) => a.label.localeCompare(b.label));
  }, [clusterVersions]);

  return (
    <MultiSelectFilter
      label={t('Cluster version')}
      options={versionFilterOptions}
      selected={selected}
      onToggle={onToggle}
      onClear={onClear}
      isLoading={isLoading}
      error={loadError}
      errorTitle={t('Could not load cluster version filter options')}
    />
  );
};

export default ClusterVersionFilter;
