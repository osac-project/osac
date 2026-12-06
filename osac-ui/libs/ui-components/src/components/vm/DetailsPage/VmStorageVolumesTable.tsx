import { useMemo, useState } from 'react';
import { Alert, Button, Pagination, Popover, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import {
  type ComputeInstanceVolume,
  type StorageTier,
  StorageTiers,
  type Volume,
  Volumes,
} from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { VolumeStatusLabel } from '@osac/ui-components/components/Volume/VolumeStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { formatSizeGib } from '@osac/ui-components/utils/detailFormatters';

import './VmStorageSection.css';

const PAGE_SIZE = 5;
const EMPTY_VALUE = '—';

export interface VmStorageVolumesTableProps {
  volumes: ComputeInstanceVolume[];
}

const volumeIdsFilter = (ids: string[]) => cel<Volume>((builder) => builder.field('id').isIn(ids));

const formatDiskName = (diskKey: string, t: TFunction): string => {
  if (diskKey === 'boot') {
    return t('Boot disk');
  }
  const match = /^disk-(\d+)$/.exec(diskKey);
  return match ? t('Disk {{index}}', { index: match[1] }) : diskKey;
};

const tierDescriptionByName = (tiers: StorageTier[]): Map<string, string> => {
  const descriptions = new Map<string, string>();
  tiers.forEach((tier) => {
    const name = tier.metadata?.name;
    const description = tier.spec?.description;
    if (name && description) {
      descriptions.set(name, description);
    }
    if (tier.id && description) {
      descriptions.set(tier.id, description);
    }
  });
  return descriptions;
};

export const VmStorageVolumesTable = ({ volumes }: VmStorageVolumesTableProps) => {
  const { t } = useTranslation();
  const [page, setPage] = useState(1);

  const ids = useMemo(
    () => volumes.map((volume) => volume.volumeId).filter((id) => id.length > 0),
    [volumes],
  );
  const filter = useMemo(() => (ids.length > 0 ? volumeIdsFilter(ids) : undefined), [ids]);

  const {
    data: volumeList,
    isLoading: isVolumesLoading,
    error: volumesError,
  } = useListResource(Volumes, { filter }, { enabled: ids.length > 0 });
  const { data: tierList } = useListResource(StorageTiers, {}, { enabled: ids.length > 0 });

  const volumesById = useMemo(
    () => new Map((volumeList?.items ?? []).map((volume) => [volume.id, volume])),
    [volumeList],
  );
  const tierDescriptions = useMemo(() => tierDescriptionByName(tierList?.items ?? []), [tierList]);

  const pageCount = Math.max(1, Math.ceil(volumes.length / PAGE_SIZE));
  const currentPage = Math.min(page, pageCount);
  const visibleVolumes = volumes.slice((currentPage - 1) * PAGE_SIZE, currentPage * PAGE_SIZE);

  const missingVolume = !isVolumesLoading && ids.some((id) => !volumesById.has(id));
  const showWarning = Boolean(volumesError) || missingVolume;

  const columnLabels = useMemo(
    () => ({
      name: t('Name'),
      volumeId: t('Volume ID'),
      size: t('Size'),
      storageTier: t('Storage tier'),
      status: t('Status'),
    }),
    [t],
  );

  const renderTier = (tierName: string | undefined) => {
    if (!tierName) {
      return EMPTY_VALUE;
    }
    const description = tierDescriptions.get(tierName);
    if (!description) {
      return tierName;
    }
    return (
      <Popover
        aria-label={t('Storage tier information')}
        headerContent={tierName}
        bodyContent={description}
        position="right"
      >
        <Button variant="link" isInline>
          {tierName}
        </Button>
      </Popover>
    );
  };

  return (
    <Stack hasGutter>
      {showWarning ? (
        <StackItem>
          <Alert isInline variant="warning" title={t('Could not load volume details')}>
            {t('Some volume details could not be loaded.')}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <Table aria-label={t('Virtual machine volumes')} variant="compact">
          <Thead>
            <Tr>
              <Th>{columnLabels.name}</Th>
              <Th>{columnLabels.volumeId}</Th>
              <Th>{columnLabels.size}</Th>
              <Th>{columnLabels.storageTier}</Th>
              <Th>{columnLabels.status}</Th>
            </Tr>
          </Thead>
          <Tbody>
            {visibleVolumes.map((entry) => {
              const volume = volumesById.get(entry.volumeId);
              return (
                <Tr key={`${entry.diskKey}:${entry.volumeId}`}>
                  <Td dataLabel={columnLabels.name}>{formatDiskName(entry.diskKey, t)}</Td>
                  <Td dataLabel={columnLabels.volumeId}>
                    <span className="osac-vm-storage-volume-id">{entry.volumeId}</span>
                  </Td>
                  <Td dataLabel={columnLabels.size}>
                    {volume ? formatSizeGib(volume.spec?.sizeGib) : EMPTY_VALUE}
                  </Td>
                  <Td dataLabel={columnLabels.storageTier}>
                    {volume ? renderTier(volume.spec?.storageTier) : EMPTY_VALUE}
                  </Td>
                  <Td dataLabel={columnLabels.status}>
                    {volume ? <VolumeStatusLabel state={volume.status?.state} /> : EMPTY_VALUE}
                  </Td>
                </Tr>
              );
            })}
          </Tbody>
        </Table>
      </StackItem>
      {volumes.length > PAGE_SIZE ? (
        <StackItem>
          <Pagination
            isCompact
            itemCount={volumes.length}
            perPage={PAGE_SIZE}
            page={currentPage}
            onSetPage={(_event, nextPage) => setPage(nextPage)}
          />
        </StackItem>
      ) : null}
    </Stack>
  );
};

export default VmStorageVolumesTable;
