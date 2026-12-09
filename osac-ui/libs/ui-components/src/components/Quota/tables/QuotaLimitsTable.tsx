import { type ReactNode, useMemo, useState } from 'react';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import {
  QuotaDefaultLimits,
  type QuotaLimit,
  QuotaLimits,
  QuotaScope,
  QuotaUsage,
} from '@osac/types';
import { useDeleteResource, useListAllResources } from '@osac/ui-components/api/use-resource';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import { quotaLimitsFilter } from '@osac/ui-components/components/Quota/utils/quotaFilters';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import QuotaLimitDialog from '../dialogs/QuotaLimitDialog';
import QuotaActionsMenu from '../shared/QuotaActionsMenu';
import QuotaDimensionName from '../shared/QuotaDimensionName';
import QuotaStatusLabel from '../shared/QuotaStatusLabel';
import QuotaUsageCell from '../shared/QuotaUsageCell';
import type {
  QuotaDimensionCeiling,
  QuotaDimensionInfo,
  QuotaUsageRow,
} from '../utils/quotaDimensions';
import {
  describeQuotaDimension,
  describeQuotaDimensions,
  filterQuotaDimensions,
  quotaDimensionCatalog,
  quotaDomainLabel,
  quotaLimitScope,
} from '../utils/quotaDimensions';

interface QuotaLimitsTableProps {
  tenant: string;
  /** Empty for a tenant override, the project path for a project limit. */
  project: string;
  scope: QuotaScope;
  usageDimensions: readonly QuotaUsageRow[];
  dimensions?: readonly QuotaDimensionInfo[];
  canEdit: boolean;
  /**
   * The limits above the editable scope: the platform defaults for a tenant
   * override, or the tenant and ancestor ceilings for a project limit.
   */
  baselineLimits?: ReadonlyMap<string, bigint>;
  /** The maximum each project limit may reach; omitted for tenant overrides. */
  maxLimits?: ReadonlyMap<string, bigint>;
  /** Loading from the scope the table belongs to, such as the tenant usage report. */
  externalLoading?: boolean;
  /** Error from the scope the table belongs to, kept out of the toolbar. */
  externalError?: unknown;
  toolbarStart?: ReactNode;
}

/**
 * One limits table for both scopes. The provider tenant view shows Default,
 * Override and usage; a project view shows Tenant ceiling, Project limit and
 * the project's usage. Every dimension with a baseline or state is a row, so
 * the table never hides a quota the tenant has.
 */
const QuotaLimitsTable = ({
  tenant,
  project,
  scope,
  usageDimensions,
  dimensions,
  canEdit,
  baselineLimits,
  maxLimits,
  externalLoading = false,
  externalError,
  toolbarStart,
}: QuotaLimitsTableProps) => {
  const { t } = useTranslation();
  const { addToast } = useToast();
  const { enabledServices } = useSession();
  const projectScope = scope === QuotaScope.PROJECT;
  const { data, isLoading, isPlaceholderData, error } = useListAllResources(
    QuotaLimits,
    quotaLimitsFilter(tenant, project),
    { enabled: tenant !== '' },
  );
  const {
    data: defaultsData,
    isLoading: defaultsLoading,
    error: defaultsError,
  } = useListAllResources(QuotaDefaultLimits, undefined, { enabled: !projectScope });
  const deleteLimit = useDeleteResource(QuotaLimits, { invalidate: [QuotaUsage] });
  const [dialogOpen, setDialogOpen] = useState(false);
  const [editing, setEditing] = useState<QuotaLimit>();
  const [createDimension, setCreateDimension] = useState<string>();
  const [deleting, setDeleting] = useState<QuotaLimit>();

  const ownLimits = useMemo(
    () =>
      (data?.items ?? []).filter(
        (limit) => (limit.metadata?.project ?? '') === project && quotaLimitScope(limit) === scope,
      ),
    [data?.items, project, scope],
  );

  const limitsByDimension = useMemo(
    () => new Map(ownLimits.map((limit) => [limit.spec?.dimension ?? '', limit])),
    [ownLimits],
  );

  const baselineByDimension = useMemo(() => {
    if (baselineLimits) {
      return baselineLimits;
    }
    return new Map(
      (defaultsData?.items ?? []).map((item) => [item.spec?.dimension ?? '', item.spec?.value]),
    );
  }, [baselineLimits, defaultsData?.items]);

  const usageByDimension = useMemo(
    () => new Map(usageDimensions.map((dimension) => [dimension.dimension, dimension])),
    [usageDimensions],
  );

  const rows = useMemo(() => {
    // A project page lists the tenant ceiling dimensions and the project state.
    // Only the provider tenant view falls back to the full presentation catalog.
    const catalogIds = (dimensions ?? (projectScope ? [] : quotaDimensionCatalog())).map(
      (entry) => entry.id,
    );
    const ids = new Set<string>([
      ...catalogIds,
      ...usageByDimension.keys(),
      ...limitsByDimension.keys(),
      ...baselineByDimension.keys(),
    ]);
    return filterQuotaDimensions(
      describeQuotaDimensions(ids).filter((info) => info.id !== ''),
      enabledServices,
    ).map((info) => ({
      info,
      limit: limitsByDimension.get(info.id),
      usage: usageByDimension.get(info.id),
      baseline: baselineByDimension.get(info.id),
    }));
  }, [
    baselineByDimension,
    dimensions,
    enabledServices,
    limitsByDimension,
    projectScope,
    usageByDimension,
  ]);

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
  const maxDimensions = useMemo<QuotaDimensionCeiling[] | undefined>(
    () =>
      maxLimits ? [...maxLimits].map(([dimension, limit]) => ({ dimension, limit })) : undefined,
    [maxLimits],
  );

  const tableError = error ?? (projectScope ? undefined : defaultsError) ?? externalError;
  const tableReady =
    !isLoading &&
    !isPlaceholderData &&
    !externalLoading &&
    !tableError &&
    (projectScope || !defaultsLoading);
  const editable = canEdit && tableReady;
  const baselineLabel = projectScope ? t('Ceiling') : t('Default');
  const limitLabel = projectScope ? t('Project limit') : t('Override');
  const emptyMessage = projectScope
    ? t('No quota dimensions are configured for this project yet.')
    : t('No quota limits are set for this tenant yet.');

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
              {editable ? (
                <ToolbarItem>
                  <Button
                    variant="primary"
                    onClick={() => openCreate()}
                    isDisabled={rows.length === 0}
                  >
                    {projectScope ? t('Set project limit') : t('Set override')}
                  </Button>
                </ToolbarItem>
              ) : null}
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
      </StackItem>
      <StackItem>
        <ListPageBody
          isLoading={
            isLoading || isPlaceholderData || externalLoading || (!projectScope && defaultsLoading)
          }
          error={tableError}
        >
          {rows.length === 0 ? (
            <EmptyState titleText={t('No quota dimensions found')} headingLevel="h2">
              <EmptyStateBody>{emptyMessage}</EmptyStateBody>
            </EmptyState>
          ) : (
            <Table
              aria-label={projectScope ? t('Project quota limits') : t('Tenant quota overrides')}
              variant="compact"
              borders
            >
              <Thead>
                <Tr>
                  <Th>{t('Dimension')}</Th>
                  <Th>{t('Service')}</Th>
                  <Th>{baselineLabel}</Th>
                  <Th>{limitLabel}</Th>
                  <Th>{t('Usage')}</Th>
                  <Th>{t('Status')}</Th>
                  {canEdit ? <Th aria-label={t('Actions')} /> : null}
                </Tr>
              </Thead>
              <Tbody>
                {rows.map(({ info, limit, usage, baseline }) => {
                  const effective = usage?.limit ?? limit?.spec?.value ?? baseline ?? 0n;
                  const used = usage?.usage ?? 0n;
                  return (
                    <Tr key={info.id}>
                      <Td dataLabel={t('Dimension')}>
                        <QuotaDimensionName dimension={info.id} secondary="id" />
                      </Td>
                      <Td dataLabel={t('Service')}>{quotaDomainLabel(t, info.domain)}</Td>
                      <Td dataLabel={baselineLabel}>
                        {baseline !== undefined
                          ? `${baseline.toString()} ${info.unit}`
                          : t('Not set (0)')}
                      </Td>
                      <Td dataLabel={limitLabel}>
                        {limit?.spec?.value !== undefined
                          ? `${limit.spec.value.toString()} ${info.unit}`
                          : t('Inherit')}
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
                          {editable ? (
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
                          ) : null}
                        </Td>
                      ) : null}
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </StackItem>
      <QuotaLimitDialog
        isOpen={dialogOpen}
        onClose={() => setDialogOpen(false)}
        tenant={tenant}
        project={projectScope ? project : ''}
        scope={scope}
        existing={editing}
        suggestedDimensions={rows.map((row) => row.info.id)}
        takenDimensions={takenDimensions}
        initialDimension={createDimension}
        catalog={dimensions}
        maxDimensions={maxDimensions}
      />
      {deleting ? (
        <DeleteResourceModal
          resourceName={describeQuotaDimension(deleting.spec?.dimension ?? '').label}
          title={t('Clear {{name}}?', {
            name: describeQuotaDimension(deleting.spec?.dimension ?? '').label,
          })}
          confirmLabel={t('Clear')}
          label={
            projectScope
              ? t('Clearing this limit makes the project inherit its current ceiling.')
              : t('Clearing this override makes the dimension fall back to the platform default.')
          }
          errorLabel={t('Failed to clear the quota limit')}
          mutation={deleteLimit}
          variables={{ id: deleting.id }}
          onClose={() => setDeleting(undefined)}
          onSuccess={() => {
            setDeleting(undefined);
            addToast({
              title: projectScope ? t('Project limit cleared') : t('Tenant override cleared'),
              variant: 'success',
            });
          }}
        />
      ) : null}
    </Stack>
  );
};

export default QuotaLimitsTable;
