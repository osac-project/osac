import { type ReactNode, useMemo, useState } from 'react';
import {
  Alert,
  Bullseye,
  Button,
  EmptyState,
  EmptyStateBody,
  Spinner,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type QuotaLimit, QuotaScope, type QuotaUsageDimension } from '@osac/types';
import {
  useDeleteQuotaLimit,
  useEnabledQuotaServices,
  useQuotaDefaults,
  useQuotaLimits,
} from '@osac/ui-components/api/v1/quota';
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
  quotaLimitScope,
} from './quotaDimensions';
import QuotaLimitDialog from './QuotaLimitDialog';
import QuotaStatusLabel from './QuotaStatusLabel';
import QuotaUsageCell from './QuotaUsageCell';

interface QuotaTenantOverridesTableProps {
  tenant: string;
  usageDimensions: readonly QuotaUsageDimension[];
  dimensions?: readonly QuotaDimensionInfo[];
  canEdit: boolean;
  toolbarStart?: ReactNode;
}

/**
 * Provider overrides for one tenant. The default, the override, the effective
 * limit and the usage live in one row, so the page needs no second measures
 * table that repeats the same numbers.
 */
const QuotaTenantOverridesTable = ({
  tenant,
  usageDimensions,
  dimensions,
  canEdit,
  toolbarStart,
}: QuotaTenantOverridesTableProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  // Tenant overrides keep the empty project name; loading only those avoids
  // draining every project's limits just to show the tenant-wide ones.
  const { data, isLoading, isPlaceholderData, error } = useQuotaLimits(tenant, '');
  const { data: defaultsData } = useQuotaDefaults();
  const deleteLimit = useDeleteQuotaLimit();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaLimit>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaLimit>();

  const ownLimits = useMemo(
    () =>
      (data?.items ?? []).filter(
        (limit) =>
          (limit.metadata?.project ?? '') === '' && quotaLimitScope(limit) === QuotaScope.TENANT,
      ),
    [data?.items],
  );

  const limitsByDimension = useMemo(
    () => new Map(ownLimits.map((limit) => [limit.spec?.dimension ?? '', limit])),
    [ownLimits],
  );

  const defaultsByDimension = useMemo(
    () =>
      new Map(
        (defaultsData?.items ?? []).map((item) => [item.spec?.dimension ?? '', item.spec?.value]),
      ),
    [defaultsData?.items],
  );

  const usageByDimension = useMemo(
    () => new Map(usageDimensions.map((dimension) => [dimension.dimension, dimension])),
    [usageDimensions],
  );

  const rows = useMemo(() => {
    const ids = new Set<string>([
      ...(dimensions ?? quotaDimensionCatalog()).map((entry) => entry.id),
      ...usageByDimension.keys(),
      ...limitsByDimension.keys(),
      ...defaultsByDimension.keys(),
    ]);
    return describeQuotaDimensions(ids)
      .filter((info) => info.id !== '' && isQuotaDimensionEnabled(info.id, enabledServices))
      .map((info) => ({
        info,
        limit: limitsByDimension.get(info.id),
        usage: usageByDimension.get(info.id),
        defaultValue: defaultsByDimension.get(info.id),
      }));
  }, [defaultsByDimension, dimensions, enabledServices, limitsByDimension, usageByDimension]);

  const openCreate = (dimension?: string) => {
    setEditing(undefined);
    setCreateDimension(dimension);
    setDialogOpen(true);
  };

  const openEdit = (limit: QuotaLimit) => {
    setEditing(limit);
    setCreateDimension(undefined);
    setDialogOpen(true);
  };

  const takenDimensions = ownLimits.map((limit) => limit.spec?.dimension ?? '').filter(Boolean);

  return (
    <Stack hasGutter>
      <StackItem>
        <Toolbar>
          <ToolbarContent>
            {toolbarStart ? (
              <ToolbarGroup>
                <ToolbarItem>{toolbarStart}</ToolbarItem>
              </ToolbarGroup>
            ) : null}
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              {canEdit ? (
                <ToolbarItem>
                  <Button variant="primary" onClick={() => openCreate()}>
                    {t('Set override')}
                  </Button>
                </ToolbarItem>
              ) : null}
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
      </StackItem>
      <StackItem>
        {isLoading || isPlaceholderData ? (
          <Bullseye>
            <Spinner />
          </Bullseye>
        ) : error ? (
          <Alert isInline variant="danger" title={t('Failed to load quota limits')}>
            {getErrorMessage(error)}
          </Alert>
        ) : rows.length === 0 ? (
          <EmptyState titleText={t('No quota dimensions found')} headingLevel="h2">
            <EmptyStateBody>{t('No quota limits are set for this tenant yet.')}</EmptyStateBody>
          </EmptyState>
        ) : (
          <Table aria-label={t('Tenant quota overrides')} variant="compact" borders>
            <Thead>
              <Tr>
                <Th>{t('Dimension')}</Th>
                <Th>{t('Service')}</Th>
                <Th>{t('Default')}</Th>
                <Th>{t('Override')}</Th>
                <Th>{t('Usage')}</Th>
                <Th>{t('Status')}</Th>
                {canEdit ? <Th aria-label={t('Actions')} /> : null}
              </Tr>
            </Thead>
            <Tbody>
              {rows.map(({ info, limit, usage, defaultValue }) => {
                const effective = usage?.limit ?? limit?.spec?.value ?? defaultValue ?? 0n;
                const used = usage?.usage ?? 0n;
                return (
                  <Tr key={info.id}>
                    <Td dataLabel={t('Dimension')}>
                      <QuotaDimensionName dimension={info.id} secondary="id" />
                    </Td>
                    <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
                    <Td dataLabel={t('Default')}>
                      {defaultValue !== undefined
                        ? `${defaultValue.toString()} ${info.unit}`
                        : t('Not set (0)')}
                    </Td>
                    <Td dataLabel={t('Override')}>
                      {limit?.spec?.value !== undefined
                        ? `${limit.spec.value.toString()} ${info.unit}`
                        : t('Inherited')}
                    </Td>
                    <Td dataLabel={t('Usage')}>
                      <QuotaUsageCell
                        usage={used}
                        limit={effective}
                        unit={info.unit}
                        label={info.label}
                      />
                    </Td>
                    <Td dataLabel={t('Status')}>
                      <QuotaStatusLabel usage={used} limit={effective} />
                    </Td>
                    {canEdit ? (
                      <Td dataLabel={t('Actions')} isActionCell>
                        <QuotaActionsMenu
                          ariaLabel={t('Actions for {{label}}', { label: info.label })}
                          actions={
                            limit
                              ? [
                                  { label: t('Edit'), onClick: () => openEdit(limit) },
                                  {
                                    label: t('Clear'),
                                    isDanger: true,
                                    onClick: () => setDeleting(limit),
                                  },
                                ]
                              : [{ label: t('Set'), onClick: () => openCreate(info.id) }]
                          }
                        />
                      </Td>
                    ) : null}
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        )}
      </StackItem>
      <QuotaLimitDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant}
        project=""
        scope={QuotaScope.TENANT}
        existing={editing}
        suggestedDimensions={rows.map((row) => row.info.id)}
        takenDimensions={takenDimensions}
        initialDimension={createDimension}
        catalog={dimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          title={t('Clear {{name}}?', {
            name: describeQuotaDimension(deleting.spec?.dimension ?? '').label,
          })}
          confirmLabel={t('Clear')}
          label={t('Clearing this override makes the dimension fall back to the platform default.')}
          errorLabel={t('Failed to clear the quota limit')}
          mutation={deleteLimit}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => setDeleting(undefined)}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaTenantOverridesTable;
