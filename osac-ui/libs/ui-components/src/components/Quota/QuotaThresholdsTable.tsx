import { useMemo, useState } from 'react';
import {
  Alert,
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Flex,
  FlexItem,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  NumberInput,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { QuotaScope, type QuotaThreshold } from '@osac/types';
import {
  useDeleteQuotaThreshold,
  useEnabledQuotaServices,
  useQuotaThresholds,
  useSaveTenantThreshold,
} from '@osac/ui-components/api/v1/quota';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaActionsMenu from './QuotaActionsMenu';
import QuotaDimensionName from './QuotaDimensionName';
import type { QuotaDimensionInfo } from './quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaDimensionCatalog,
  quotaDomainLabel,
} from './quotaDimensions';
import QuotaThresholdDialog from './QuotaThresholdDialog';

const DEFAULT_PERCENT = 80;
const APPLY_TITLE_ID = 'quota-thresholds-apply-title';
const RESET_TITLE_ID = 'quota-thresholds-reset-title';

interface QuotaThresholdsTableProps {
  tenant: string;
  dimensions?: readonly QuotaDimensionInfo[];
  suggestedDimensions?: readonly string[];
}

const clampPercent = (value: number): number => Math.min(100, Math.max(1, Math.round(value)));

/** Tenant warning thresholds: one table row per dimension, unset rows at 80%. */
const QuotaThresholdsTable = ({
  tenant,
  dimensions,
  suggestedDimensions = [],
}: QuotaThresholdsTableProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { data, isLoading, error } = useQuotaThresholds(tenant);
  const { save: saveThreshold } = useSaveTenantThreshold();
  const deleteThreshold = useDeleteQuotaThreshold();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaThreshold>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaThreshold>();
  const [applyPercent, setApplyPercent] = useState(DEFAULT_PERCENT);
  const [applyOpen, setApplyOpen] = useState(false);
  const [isApplying, setIsApplying] = useState(false);
  const [resetOpen, setResetOpen] = useState(false);
  const [isResetting, setIsResetting] = useState(false);
  const [actionError, setActionError] = useState<string>();

  const thresholds = useMemo(
    () =>
      (data?.items ?? []).filter(
        (threshold) =>
          (threshold.metadata?.project ?? '') === '' && threshold.spec?.scope === QuotaScope.TENANT,
      ),
    [data?.items],
  );

  const thresholdsByDimension = useMemo(
    () => new Map(thresholds.map((threshold) => [threshold.spec?.dimension ?? '', threshold])),
    [thresholds],
  );

  const catalog = dimensions ?? quotaDimensionCatalog();

  const visibleDimensions: QuotaDimensionInfo[] = useMemo(
    () =>
      describeQuotaDimensions([
        ...catalog.map((entry) => entry.id),
        ...suggestedDimensions,
        ...thresholdsByDimension.keys(),
      ]).filter((info) => isQuotaDimensionEnabled(info.id, enabledServices)),
    [catalog, enabledServices, suggestedDimensions, thresholdsByDimension],
  );

  const rows = useMemo(
    () =>
      visibleDimensions.map((info) => ({
        info,
        threshold: thresholdsByDimension.get(info.id),
      })),
    [thresholdsByDimension, visibleDimensions],
  );

  // A threshold needs a limit, so apply-to-all only targets dimensions the usage
  // report already prices; the static catalog would include limits that do not exist.
  const applyTargets: QuotaDimensionInfo[] = useMemo(
    () =>
      describeQuotaDimensions([...suggestedDimensions, ...thresholdsByDimension.keys()]).filter(
        (info) => isQuotaDimensionEnabled(info.id, enabledServices),
      ),
    [enabledServices, suggestedDimensions, thresholdsByDimension],
  );

  const openCreate = (dimension?: string) => {
    setEditing(undefined);
    setCreateDimension(dimension);
    setDialogOpen(true);
  };

  const openEdit = (threshold: QuotaThreshold) => {
    setEditing(threshold);
    setCreateDimension(undefined);
    setDialogOpen(true);
  };

  const savePercent = async (dimension: string, percent: number) => {
    await saveThreshold({
      tenant,
      dimension,
      percent,
      existing: thresholdsByDimension.get(dimension),
    });
  };

  const applyToAll = async () => {
    setActionError(undefined);
    setIsApplying(true);
    const percent = clampPercent(applyPercent);
    try {
      for (const dimension of applyTargets) {
        await savePercent(dimension.id, percent);
      }
    } catch (caught) {
      setActionError(getErrorMessage(caught));
    } finally {
      setIsApplying(false);
    }
  };

  const resetDefaults = async () => {
    setActionError(undefined);
    setIsResetting(true);
    try {
      for (const threshold of thresholds) {
        await deleteThreshold.mutateAsync({ id: threshold.id });
      }
      setResetOpen(false);
    } catch (caught) {
      setActionError(getErrorMessage(caught));
    } finally {
      setIsResetting(false);
    }
  };

  return (
    <Stack hasGutter>
      <StackItem>
        <Toolbar>
          <ToolbarContent>
            <ToolbarGroup>
              <ToolbarItem>
                <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                  <FlexItem>
                    <NumberInput
                      value={applyPercent}
                      min={1}
                      max={100}
                      widthChars={2}
                      unit="%"
                      isDisabled={isApplying || isResetting}
                      inputAriaLabel={t('Apply to all dimensions warning threshold percent')}
                      minusBtnAriaLabel={t('Decrease apply-to-all threshold')}
                      plusBtnAriaLabel={t('Increase apply-to-all threshold')}
                      onMinus={() => setApplyPercent((current) => clampPercent(current - 1))}
                      onPlus={() => setApplyPercent((current) => clampPercent(current + 1))}
                      onChange={(event) => {
                        const next = Number(event.currentTarget.value);
                        if (Number.isFinite(next)) {
                          setApplyPercent(clampPercent(next));
                        }
                      }}
                    />
                  </FlexItem>
                  <FlexItem>
                    <Button
                      variant="secondary"
                      onClick={() => setApplyOpen(true)}
                      isDisabled={isApplying || isResetting}
                      isLoading={isApplying}
                    >
                      {t('Apply to all')}
                    </Button>
                  </FlexItem>
                  <FlexItem>
                    <Button
                      variant="link"
                      onClick={() => setResetOpen(true)}
                      isDisabled={isApplying || isResetting}
                    >
                      {t('Reset defaults')}
                    </Button>
                  </FlexItem>
                </Flex>
              </ToolbarItem>
            </ToolbarGroup>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                <Button variant="primary" onClick={() => openCreate()}>
                  {t('Set warning threshold')}
                </Button>
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
      </StackItem>
      {actionError ? (
        <StackItem>
          <Alert variant="danger" isInline title={t('Failed to save the warning threshold')}>
            {actionError}
          </Alert>
        </StackItem>
      ) : null}
      <StackItem>
        <Content component="p">
          {t(
            'Set the usage percentage at which a warning is recorded for each dimension. The default is 80%.',
          )}
        </Content>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error}>
          {rows.length === 0 ? (
            <EmptyState titleText={t('No warning thresholds found')} headingLevel="h2">
              <EmptyStateBody>
                {t('No warning thresholds are set. Dimensions warn at 80% by default.')}
              </EmptyStateBody>
            </EmptyState>
          ) : (
            <Table aria-label={t('Quota warning thresholds')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Dimension')}</Th>
                  <Th>{t('Service')}</Th>
                  <Th>{t('Warning at')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {rows.map(({ info, threshold }) => {
                  const percent = threshold?.spec?.percent ?? DEFAULT_PERCENT;
                  return (
                    <Tr key={info.id}>
                      <Td dataLabel={t('Dimension')}>
                        <QuotaDimensionName dimension={info.id} secondary="id" />
                      </Td>
                      <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
                      <Td dataLabel={t('Warning at')}>
                        <Stack>
                          <StackItem>{t('{{percent}}% of limit', { percent })}</StackItem>
                          {!threshold ? (
                            <StackItem>
                              <Content component="small">{t('Default')}</Content>
                            </StackItem>
                          ) : null}
                        </Stack>
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <QuotaActionsMenu
                          ariaLabel={t('Actions for {{label}}', { label: info.label })}
                          actions={
                            threshold
                              ? [
                                  { label: t('Edit'), onClick: () => openEdit(threshold) },
                                  {
                                    label: t('Delete'),
                                    isDanger: true,
                                    onClick: () => setDeleting(threshold),
                                  },
                                ]
                              : [{ label: t('Set'), onClick: () => openCreate(info.id) }]
                          }
                        />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </StackItem>
      <QuotaThresholdDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant}
        existing={editing}
        initialDimension={createDimension}
        takenDimensions={[...thresholdsByDimension.keys()]}
        dimensions={visibleDimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          label={t('Deleting this threshold stops warnings for this dimension.')}
          errorLabel={t('Failed to delete the warning threshold')}
          mutation={deleteThreshold}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => setDeleting(undefined)}
        />
      ) : null}
      <Modal
        variant="small"
        isOpen={applyOpen}
        onClose={isApplying ? undefined : () => setApplyOpen(false)}
        aria-labelledby={APPLY_TITLE_ID}
      >
        <ModalHeader
          title={t('Apply {{percent}}% to all dimensions?', { percent: applyPercent })}
          titleIconVariant="warning"
          labelId={APPLY_TITLE_ID}
        />
        <ModalBody>
          {t('This overwrites every custom threshold in the tenant with the same percentage.')}
        </ModalBody>
        <ModalFooter>
          <Button
            variant="primary"
            onClick={() => {
              setApplyOpen(false);
              void applyToAll();
            }}
            isDisabled={isApplying}
            isLoading={isApplying}
          >
            {t('Apply to all')}
          </Button>
          <Button variant="link" onClick={() => setApplyOpen(false)} isDisabled={isApplying}>
            {t('Cancel')}
          </Button>
        </ModalFooter>
      </Modal>
      <Modal
        variant="small"
        isOpen={resetOpen}
        onClose={isResetting ? undefined : () => setResetOpen(false)}
        aria-labelledby={RESET_TITLE_ID}
      >
        <ModalHeader
          title={t('Reset warning thresholds?')}
          titleIconVariant="warning"
          labelId={RESET_TITLE_ID}
        />
        <ModalBody>
          {t(
            'This deletes every tenant-level warning threshold and returns all dimensions to the 80% default.',
          )}
        </ModalBody>
        <ModalFooter>
          <Button
            variant="danger"
            onClick={() => void resetDefaults()}
            isDisabled={isResetting}
            isLoading={isResetting}
          >
            {t('Reset defaults')}
          </Button>
          <Button variant="link" onClick={() => setResetOpen(false)} isDisabled={isResetting}>
            {t('Cancel')}
          </Button>
        </ModalFooter>
      </Modal>
    </Stack>
  );
};

export default QuotaThresholdsTable;
