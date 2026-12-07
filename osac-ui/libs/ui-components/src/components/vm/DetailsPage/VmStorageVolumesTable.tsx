import { useMemo, useState } from 'react';
import { Alert, Button, Pagination, Popover, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import { type ComputeInstanceVolume, StorageTiers, type Volume, Volumes } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { VolumeStatusLabel } from '@osac/ui-components/components/Volume/VolumeStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { displayValue, formatSizeGib } from '@osac/ui-components/utils/detailFormatters';

import './VmDetailsTable.css';

const DEFAULT_PAGE_SIZE = 5;
const PAGE_SIZE_OPTIONS = [
  { title: '5', value: 5 },
  { title: '10', value: 10 },
];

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

export const VmStorageVolumesTable = ({ volumes }: VmStorageVolumesTableProps) => {
  const { t } = useTranslation();
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(DEFAULT_PAGE_SIZE);

  const ids = useMemo(
    () => [...new Set(volumes.map((volume) => volume.volumeId).filter((id) => id.length > 0))],
    [volumes],
  );
  const filter = useMemo(() => (ids.length > 0 ? volumeIdsFilter(ids) : undefined), [ids]);

  const {
    data: volumeList,
    isLoading: isVolumesLoading,
    isPlaceholderData,
    error: volumesError,
  } = useListResource(Volumes, { filter }, { enabled: ids.length > 0 });

  const { data: storageTierList } = useListResource(
    StorageTiers,
    {},
    { enabled: volumes.length > 0 },
  );

  const volumesById = useMemo(
    () => new Map((volumeList?.items ?? []).map((volume) => [volume.id, volume])),
    [volumeList],
  );

  const storageTiersByName = useMemo(
    () =>
      new Map((storageTierList?.items ?? []).map((tier) => [tier.metadata?.name ?? tier.id, tier])),
    [storageTierList],
  );

  const pageCount = Math.max(1, Math.ceil(volumes.length / perPage));
  const currentPage = Math.min(page, pageCount);
  const visibleVolumes = volumes.slice((currentPage - 1) * perPage, currentPage * perPage);

  const volumeDetailsLoading = isVolumesLoading || isPlaceholderData;
  const missingVolume = !volumeDetailsLoading && ids.some((id) => !volumesById.has(id));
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
        <div className="osac-vm-detail-table-container">
          <Table
            aria-label={t('Virtual machine volumes')}
            variant="compact"
            borders={false}
            className="osac-vm-detail-table osac-vm-storage-volumes"
          >
            <Thead>
              <Tr>
                <Th width={10}>{columnLabels.name}</Th>
                <Th width={30}>{columnLabels.volumeId}</Th>
                <Th>{columnLabels.size}</Th>
                <Th>{columnLabels.storageTier}</Th>
                <Th>{columnLabels.status}</Th>
              </Tr>
            </Thead>
            <Tbody>
              {visibleVolumes.map((entry) => {
                const volume = volumeDetailsLoading ? undefined : volumesById.get(entry.volumeId);
                const storageTierName = volume?.spec?.storageTier;
                const storageTier = storageTierName
                  ? storageTiersByName.get(storageTierName)
                  : undefined;
                const storageTierDescription = storageTier?.spec?.description?.trim();
                return (
                  <Tr key={entry.diskKey}>
                    <Td dataLabel={columnLabels.name}>{formatDiskName(entry.diskKey, t)}</Td>
                    <Td dataLabel={columnLabels.volumeId} modifier="breakWord">
                      <span>{displayValue(entry.volumeId)}</span>
                    </Td>
                    <Td dataLabel={columnLabels.size}>{formatSizeGib(volume?.spec?.sizeGib)}</Td>
                    <Td dataLabel={columnLabels.storageTier}>
                      {storageTierDescription && storageTierName ? (
                        <Popover
                          aria-label={storageTierName}
                          bodyContent={storageTierDescription}
                          headerContent={storageTierName}
                          position="right"
                        >
                          <Button variant="link" isInline aria-label={storageTierName}>
                            {storageTierName}
                          </Button>
                        </Popover>
                      ) : (
                        displayValue(storageTierName)
                      )}
                    </Td>
                    <Td dataLabel={columnLabels.status}>
                      {volume ? <VolumeStatusLabel state={volume.status?.state} /> : displayValue()}
                    </Td>
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
          {volumes.length > DEFAULT_PAGE_SIZE ? (
            <Pagination
              className="osac-vm-detail-table-pagination"
              isCompact
              itemCount={volumes.length}
              perPage={perPage}
              perPageOptions={PAGE_SIZE_OPTIONS}
              page={currentPage}
              variant="bottom"
              onSetPage={(_event, nextPage) => setPage(nextPage)}
              onPerPageSelect={(_event, nextPerPage) => {
                setPerPage(nextPerPage);
                setPage(1);
              }}
            />
          ) : null}
        </div>
      </StackItem>
    </Stack>
  );
};

export default VmStorageVolumesTable;
