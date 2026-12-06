import { useMemo, useState } from 'react';
import { Alert, Pagination, Stack, StackItem } from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import { type Volume, VolumeState, Volumes } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { ResourceStatusLabel } from '@osac/ui-components/components/Resource/ResourceStatusLabel';
import { VolumeStatusLabel } from '@osac/ui-components/components/Volume/VolumeStatusLabel';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { displayValue, formatSizeGib } from '@osac/ui-components/utils/detailFormatters';

import './VmDetailsTable.css';
import './VmStorageSection.css';

const DEFAULT_PAGE_SIZE = 5;
const PAGE_SIZE_OPTIONS = [
  { title: '5', value: 5 },
  { title: '10', value: 10 },
];

/**
 * One row in the storage table: a disk declared in the ComputeInstance spec,
 * enriched with the Volume registered for it once status reports one.
 */
export interface VmStorageEntry {
  diskKey: string;
  /** ID of the registered Volume; empty while registration is still pending. */
  volumeId?: string;
  /** Spec size in GiB, used until the Volume record is available. */
  sizeGib?: number;
  /** Spec storage tier name, used until the Volume record is available. */
  storageTier?: string;
}

export interface VmStorageVolumesTableProps {
  entries: VmStorageEntry[];
}

const volumeIdsFilter = (ids: string[]) => cel<Volume>((builder) => builder.field('id').isIn(ids));

const formatDiskName = (diskKey: string, t: TFunction): string => {
  if (diskKey === 'boot') {
    return t('Boot disk');
  }
  const match = /^disk-(\d+)$/.exec(diskKey);
  return match ? t('Disk {{index}}', { index: match[1] }) : diskKey;
};

export const VmStorageVolumesTable = ({ entries }: VmStorageVolumesTableProps) => {
  const { t } = useTranslation();
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = useState(DEFAULT_PAGE_SIZE);

  const ids = useMemo(
    () => entries.map((entry) => entry.volumeId ?? '').filter((id) => id.length > 0),
    [entries],
  );
  const filter = useMemo(() => (ids.length > 0 ? volumeIdsFilter(ids) : undefined), [ids]);

  const {
    data: volumeList,
    isLoading: isVolumesLoading,
    error: volumesError,
  } = useListResource(Volumes, { filter }, { enabled: ids.length > 0 });

  const volumesById = useMemo(
    () => new Map((volumeList?.items ?? []).map((volume) => [volume.id, volume])),
    [volumeList],
  );

  const pageCount = Math.max(1, Math.ceil(entries.length / perPage));
  const currentPage = Math.min(page, pageCount);
  const visibleVolumes = entries.slice((currentPage - 1) * perPage, currentPage * perPage);

  const missingVolume = !isVolumesLoading && ids.some((id) => !volumesById.has(id));
  const showWarning = Boolean(volumesError) || missingVolume;

  const columnLabels = useMemo(
    () => ({
      name: t('Name'),
      volumeName: t('Volume name'),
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
                <Th width={30}>{columnLabels.volumeName}</Th>
                <Th>{columnLabels.size}</Th>
                <Th>{columnLabels.storageTier}</Th>
                <Th>{columnLabels.status}</Th>
              </Tr>
            </Thead>
            <Tbody>
              {visibleVolumes.map((entry) => {
                const volume = entry.volumeId ? volumesById.get(entry.volumeId) : undefined;
                const volumeName = volume?.metadata?.name || '';
                const size =
                  volume?.spec?.sizeGib ??
                  (entry.sizeGib !== undefined ? BigInt(entry.sizeGib) : undefined);
                return (
                  <Tr key={entry.diskKey}>
                    <Td dataLabel={columnLabels.name}>{formatDiskName(entry.diskKey, t)}</Td>
                    <Td dataLabel={columnLabels.volumeName} modifier="breakWord">
                      {displayValue(volumeName)}
                    </Td>
                    <Td dataLabel={columnLabels.size}>{formatSizeGib(size)}</Td>
                    <Td dataLabel={columnLabels.storageTier}>
                      {displayValue(volume?.spec?.storageTier ?? entry.storageTier)}
                    </Td>
                    <Td dataLabel={columnLabels.status}>
                      {volume ? (
                        volume.status?.state === VolumeState.AVAILABLE ? (
                          <ResourceStatusLabel status="ready" text={t('Attached')} />
                        ) : (
                          <VolumeStatusLabel state={volume.status?.state} />
                        )
                      ) : entry.volumeId ? (
                        displayValue()
                      ) : (
                        <ResourceStatusLabel status="progressing" text={t('Registering')} />
                      )}
                    </Td>
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
          {entries.length > DEFAULT_PAGE_SIZE ? (
            <Pagination
              className="osac-vm-detail-table-pagination"
              isCompact
              itemCount={entries.length}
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
