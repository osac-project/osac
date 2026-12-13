import { useMemo } from 'react';

import { DiskImage } from '@osac/types';
import MultiSelectFilter from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface DiskImageFilterProps {
  selected: string[];
  diskImages: DiskImage[];
  isLoading: boolean;
  loadError?: unknown;
  onToggleDiskImage: (diskImage: string) => void;
  onClearDiskImages: () => void;
}

const DiskImageFilter = ({
  selected,
  diskImages,
  isLoading,
  loadError,
  onToggleDiskImage,
  onClearDiskImages,
}: DiskImageFilterProps) => {
  const { t } = useTranslation();

  const diskImageOptions = useMemo(() => {
    const names = diskImages
      .map((diskImage) => diskImage.metadata?.name?.trim())
      .filter((name): name is string => name !== undefined);
    const diskImageNames = [...new Set(names)].sort((left, right) => left.localeCompare(right));
    return diskImageNames.map((name) => ({
      value: name,
      label: name,
    }));
  }, [diskImages]);

  return (
    <MultiSelectFilter
      label={t('Disk image')}
      options={diskImageOptions}
      selected={selected}
      onToggle={onToggleDiskImage}
      onClear={onClearDiskImages}
      isLoading={isLoading}
      error={loadError}
      errorTitle={t('Unable to load disk images')}
    />
  );
};

export default DiskImageFilter;
