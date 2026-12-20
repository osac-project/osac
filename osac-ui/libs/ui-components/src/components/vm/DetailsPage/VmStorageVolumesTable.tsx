import { useMemo, useState } from 'react';
import {
  Alert,
  AlertGroup,
  Button,
  Flex,
  FlexItem,
  Label,
  Pagination,
  Popover,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type ComputeInstanceVolume, StorageTiers, type Volume, Volumes } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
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

const VmStorageVolumesTable = ({ volumes }: VmStorageVolumesTableProps) => {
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
  } = useListResource(
    Volumes,
    { filter, limit: ids.length > 0 ? ids.length : undefined },
    { enabled: ids.length > 0 },
  );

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
  // A truncated response (server-side page cap) cannot prove a Volume is
  // missing; only treat absent IDs as missing when the full set was returned.
  const listTruncated = (volumeList?.size ?? 0) < (volumeList?.total ?? 0);
  const missingVolume =
    !volumeDetailsLoading && !listTruncated && ids.some((id) => !volumesById.has(id));
  const showWarning = Boolean(volumesError) || missingVolume;

  const columnLabels = useMemo(
    () => ({
      volumeName: t('Volume name'),
      size: t('Size'),
      storageTier: t('Storage tier'),
    }),
    [t],
  );

  return (
    <Stack hasGutter>
      {showWarning ? (
        <StackItem>
          <AlertGroup isLiveRegion>
            <Alert isInline variant="warning" title={t('Could not load volume details')}>
              {t('Some volume details could not be loaded.')}
            </Alert>
          </AlertGroup>
        </StackItem>
      ) : null}
      <StackItem>
        <div className="osac-vm-detail-table-container">
          <Table
            aria-label={t('Virtual machine volumes')}
            variant="compact"
            borders={false}
            className="osac-vm-detail-table"
          >
            <Thead>
              <Tr>
                <Th width={50}>{columnLabels.volumeName}</Th>
                <Th>{columnLabels.size}</Th>
                <Th>{columnLabels.storageTier}</Th>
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
                    <Td dataLabel={columnLabels.volumeName} modifier="breakWord">
                      <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                        <FlexItem>
                          {displayValue(volume?.metadata?.name || entry.volumeId)}
                        </FlexItem>
                        {entry.diskKey === 'boot' ? (
                          <FlexItem>
                            <Label color="grey" variant="outline">
                              {t('Boot disk')}
                            </Label>
                          </FlexItem>
                        ) : null}
                      </Flex>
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
