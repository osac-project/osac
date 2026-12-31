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

import { QuotaScope, type QuotaThreshold, QuotaThresholds } from '@osac/types';
import { useDeleteResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu from '@osac/ui-components/components/Primitives/ActionsMenu';
import { quotaThresholdsFilter } from '@osac/ui-components/components/Quota/utils/quotaFilters';
import { useSaveTenantThreshold } from '@osac/ui-components/components/Quota/utils/useSaveTenantThreshold';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import QuotaThresholdDialog from '../dialogs/QuotaThresholdDialog';
import QuotaDimensionName from '../shared/QuotaDimensionName';
import type { QuotaDimensionInfo } from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  quotaDomainLabel,
} from '../utils/quotaDimensions';

const DEFAULT_PERCENT = 80;
const APPLY_TITLE_ID = 'quota-thresholds-apply-title';
const RESET_TITLE_ID = 'quota-thresholds-reset-title';

interface QuotaThresholdsTableProps {
  tenant: string;
  suggestedDimensions?: readonly string[];
}

const clampPercent = (value: number): number => Math.min(100, Math.max(1, Math.round(value)));

/** Tenant warning thresholds: one table row per dimension, unset rows at 80%. */
const QuotaThresholdsTable = ({ tenant, suggestedDimensions = [] }: QuotaThresholdsTableProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const { enabledServices } = useSession();
  const { data, isLoading, error } = useListAllResources(
    QuotaThresholds,
    quotaThresholdsFilter(tenant),
    { enabled: tenant !== '' },
  );
  const { save: saveThreshold } = useSaveTenantThreshold();
  const deleteThreshold = useDeleteResource(QuotaThresholds);
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaThreshold>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaThreshold>();
  const [applyPercent, setApplyPercent] = useState(DEFAULT_PERCENT);
  const [applyOpen, setApplyOpen] = useState(false);
  const [isApplying, setIsApplying] = useState(false);
  const [resetOpen, setResetOpen] = useState(false);
  const [isResetting, setIsResetting] = useState(false);
  const [applyError, setApplyError] = useState<string>();
  const [resetError, setResetError] = useState<string>();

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

  // A threshold needs a limit to watch, so only dimensions the usage report
  // prices are offered. The backend rejects a threshold without a limit.
  // Do not reintroduce thresholds whose limit is zero: TenantQuotasPage removes
  // limit-0 dimensions from suggestedDimensions; row construction must come only
  // from positive-limit suggestedDimensions, not from existing threshold keys.
  const rows = useMemo(
    () =>
      filterQuotaDimensions(describeQuotaDimensions(suggestedDimensions), enabledServices).map(
        (info) => ({
          info,
          threshold: thresholdsByDimension.get(info.id),
        }),
      ),
    [enabledServices, suggestedDimensions, thresholdsByDimension],
  );

  // A threshold needs a limit, so apply-to-all only targets dimensions the
  // usage report already prices; the static catalog would include limits that
  // do not exist.
  const applyTargets: QuotaDimensionInfo[] = useMemo(
    () => filterQuotaDimensions(describeQuotaDimensions(suggestedDimensions), enabledServices),
    [enabledServices, suggestedDimensions],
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
    setApplyError(undefined);
    setIsApplying(true);
    const percent = clampPercent(applyPercent);
    try {
      for (const dimension of applyTargets) {
        await savePercent(dimension.id, percent);
      }
      addToast({ title: t('Warning thresholds updated'), variant: 'success' });
      setApplyOpen(false);
    } catch (caught) {
      setApplyError(getErrorMessage(caught));
    } finally {
      setIsApplying(false);
    }
  };

  const resetDefaults = async () => {
    setResetError(undefined);
    setIsResetting(true);
    try {
      for (const threshold of thresholds) {
        await deleteThreshold.mutateAsync({ id: threshold.id });
      }
      addToast({ title: t('Warning thresholds reset'), variant: 'success' });
      setResetOpen(false);
    } catch (caught) {
      setResetError(getErrorMessage(caught));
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
                      onClick={() => {
                        setApplyError(undefined);
                        setApplyOpen(true);
                      }}
                      isDisabled={isApplying || isResetting || applyTargets.length === 0}
                      isLoading={isApplying}
                    >
                      {t('Apply to all')}
                    </Button>
                  </FlexItem>
                  <FlexItem>
                    <Button
                      variant="link"
                      onClick={() => {
                        setResetError(undefined);
                        setResetOpen(true);
                      }}
                      isDisabled={isApplying || isResetting || thresholds.length === 0}
                    >
                      {t('Reset defaults')}
                    </Button>
                  </FlexItem>
                </Flex>
              </ToolbarItem>
            </ToolbarGroup>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                <Button
                  variant="primary"
                  onClick={() => openCreate()}
                  isDisabled={applyTargets.length === 0}
                >
                  {t('Set warning threshold')}
                </Button>
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
      </StackItem>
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
                {t('No dimension has a limit yet, so no warning threshold can be set.')}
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
                          <StackItem>
                            <Content component="small">
                              {threshold ? t('Set') : t('Default')}
                            </Content>
                          </StackItem>
                        </Stack>
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ActionsMenu
                          ariaLabel={t('Actions for {{label}}', { label: info.label })}
                          actions={
                            threshold
                              ? [
                                  { label: t('Edit'), onClick: () => openEdit(threshold) },
                                  {
                                    label: t('Clear'),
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
      {dialogOpen ? (
        <QuotaThresholdDialog
          onClose={() => setDialogOpen(false)}
          tenant={tenant}
          existing={editing}
          initialDimension={createDimension}
          takenDimensions={[...thresholdsByDimension.keys()]}
          suggestedDimensions={suggestedDimensions}
        />
      ) : null}
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          title={t('Clear {{name}}?', {
            name: describeQuotaDimension(deleting.spec?.dimension ?? '').label,
          })}
          confirmLabel={t('Clear')}
          label={t('Clearing this threshold makes the dimension warn at the 80% default again.')}
          errorLabel={t('Failed to clear the warning threshold')}
          mutation={deleteThreshold}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            setDeleting(undefined);
            addToast({ title: t('Warning threshold cleared'), variant: 'success' });
          }}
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
          <Stack hasGutter>
            {applyError ? (
              <StackItem>
                <Alert variant="danger" isInline title={t('Failed to save the warning threshold')}>
                  {applyError}
                </Alert>
              </StackItem>
            ) : null}
            <StackItem>
              {t('This overwrites every custom threshold in the tenant with the same percentage.')}
            </StackItem>
          </Stack>
        </ModalBody>
        <ModalFooter>
          <Button
            variant="primary"
            onClick={() => void applyToAll()}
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
          <Stack hasGutter>
            {resetError ? (
              <StackItem>
                <Alert variant="danger" isInline title={t('Failed to save the warning threshold')}>
                  {resetError}
                </Alert>
              </StackItem>
            ) : null}
            <StackItem>
              {t(
                'This deletes every tenant-level warning threshold and returns all dimensions to the 80% default.',
              )}
            </StackItem>
          </Stack>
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
