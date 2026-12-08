import { useEffect, useMemo, useRef, useState } from 'react';
import {
  Button,
  Content,
  Flex,
  FlexItem,
  Label,
  Stack,
  StackItem,
  TextInput,
} from '@patternfly/react-core';
import MinusIcon from '@patternfly/react-icons/dist/esm/icons/minus-icon';
import PlusIcon from '@patternfly/react-icons/dist/esm/icons/plus-icon';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';
import type { TFunction } from 'i18next';

import {
  type QuotaLimit,
  QuotaLimits,
  QuotaScope,
  QuotaUsage,
  type QuotaUsageDimension,
  type QuotaUsageProject,
} from '@osac/types';
import { useInvalidateServiceQueries } from '@osac/ui-components/api/use-resource';
import {
  useCreateQuotaLimit,
  useEnabledQuotaServices,
  useQuotaLimits,
  useQuotaUsage,
  useUpdateQuotaLimit,
} from '@osac/ui-components/api/v1/quota';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  type QuotaDimensionCeiling,
  type QuotaDimensionInfo,
  describeQuotaDimension,
  describeQuotaDimensions,
  isQuotaDimensionEnabled,
  quotaResourceName,
} from './quotaDimensions';

interface QuotaProjectsTableProps {
  tenant: string;
  projects: readonly QuotaUsageProject[];
  /** Tenant and ancestor ceilings per project; computed from the usage report when omitted. */
  ceilingsFor?: (project: string) => readonly QuotaDimensionCeiling[];
}

interface QuotaCellProps {
  tenant: string;
  project: string;
  dimension: string;
  label: string;
  usage: bigint;
  max: bigint;
  ownLimit?: QuotaLimit;
  isDisabled?: boolean;
}

type ProjectStatus = 'ok' | 'near' | 'critical' | 'over';

const SAVE_DEBOUNCE_MS = 800;
const VCPU_DIMENSION = 'compute.vcpus';
const MEMORY_DIMENSION = 'compute.memory_gib';
const IMAGES_DIMENSION = 'images.count';
const GPU_DIMENSION_PREFIX = 'compute.gpu.';

const STATUS_COLOR = {
  ok: 'green',
  near: 'orange',
  critical: 'red',
  over: 'red',
} as const;

const STATUS_RANK: Record<ProjectStatus, number> = {
  ok: 0,
  near: 1,
  critical: 2,
  over: 3,
};

/** One chip per row: the tightest of the project's dimensions decides. */
const projectStatus = (dimensions: readonly QuotaUsageDimension[]): ProjectStatus => {
  let worst: ProjectStatus = 'ok';
  for (const dimension of dimensions) {
    let status: ProjectStatus = 'ok';
    if (dimension.usage > dimension.limit) {
      status = 'over';
    } else if (dimension.limit > 0n) {
      const percent = (Number(dimension.usage) / Number(dimension.limit)) * 100;
      if (percent >= 90) {
        status = 'critical';
      } else if (percent >= 75) {
        status = 'near';
      }
    }
    if (STATUS_RANK[status] > STATUS_RANK[worst]) {
      worst = status;
    }
  }
  return worst;
};

const statusLabel = (t: TFunction, status: ProjectStatus): string => {
  switch (status) {
    case 'over':
      return t('Over limit');
    case 'critical':
      return t('Critical');
    case 'near':
      return t('Near limit');
    default:
      return t('OK');
  }
};

/** `compute.gpu.h100` reads as `H100` in the per-model summary. */
const gpuModelName = (dimension: string): string => {
  const model = dimension.slice(GPU_DIMENSION_PREFIX.length).split(/[/.]/).filter(Boolean).at(-1);
  return (model ?? dimension).toUpperCase();
};

const parentOf = (project: string): string | undefined =>
  project.includes('.') ? project.slice(0, project.lastIndexOf('.')) : undefined;

/** Parents precede their descendants, keeping the server's order between siblings. */
const treeOrder = (projects: readonly QuotaUsageProject[]): QuotaUsageProject[] => {
  const known = new Set(projects.map((project) => project.project));
  const children = new Map<string | undefined, QuotaUsageProject[]>();
  for (const project of projects) {
    const parent = parentOf(project.project);
    const key = parent !== undefined && known.has(parent) ? parent : undefined;
    children.set(key, [...(children.get(key) ?? []), project]);
  }
  const ordered: QuotaUsageProject[] = [];
  const visit = (parent?: string) => {
    for (const project of children.get(parent) ?? []) {
      ordered.push(project);
      visit(project.project);
    }
  };
  visit();
  return ordered;
};

/**
 * One editable quota dimension for one project. The input holds the project's
 * own limit; an empty input means the project inherits its effective ceiling.
 * Changes are debounced, then saved with optimistic locking.
 */
const QuotaCell = ({
  tenant,
  project,
  dimension,
  label,
  usage,
  max,
  ownLimit,
  isDisabled = false,
}: QuotaCellProps) => {
  const { t } = useTranslation();
  const createLimit = useCreateQuotaLimit();
  const updateLimit = useUpdateQuotaLimit();
  const invalidate = useInvalidateServiceQueries();
  const savedValue = ownLimit?.spec?.value?.toString() ?? '';
  const [value, setValue] = useState(savedValue);
  const [saveError, setSaveError] = useState<string>();
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const previousSaved = useRef(savedValue);
  const latestLimit = useRef(ownLimit);
  const busy = useRef(false);
  const queued = useRef<string | undefined>(undefined);
  const isSaving = createLimit.isPending || updateLimit.isPending;

  useEffect(() => {
    latestLimit.current = ownLimit;
  }, [ownLimit]);

  useEffect(() => {
    const previous = previousSaved.current;
    previousSaved.current = savedValue;
    // Keep a draft the user typed while another refresh was in flight.
    setValue((current) => (current === previous ? savedValue : current));
  }, [savedValue]);

  useEffect(
    () => () => {
      if (timer.current !== undefined) {
        clearTimeout(timer.current);
      }
    },
    [],
  );

  const clamp = (next: bigint): bigint => {
    if (next < 0n) {
      return 0n;
    }
    return next > max ? max : next;
  };

  const persist = async (next: string) => {
    if (next === '') {
      // There is no API to clear a limit, so an emptied field falls back to the saved value.
      const limit = latestLimit.current;
      if (limit) {
        setValue(limit.spec?.value?.toString() ?? '');
      }
      return;
    }
    if (busy.current) {
      queued.current = next;
      return;
    }
    busy.current = true;
    setSaveError(undefined);
    try {
      const nextValue = BigInt(next);
      const limit = latestLimit.current;
      if (limit?.spec?.value === nextValue) {
        return;
      }
      if (limit) {
        const updated = await updateLimit.mutateAsync({
          object: {
            id: limit.id,
            metadata: {
              name: limit.metadata?.name ?? quotaResourceName(dimension),
              tenant,
              project,
              version: limit.metadata?.version,
            },
            spec: { dimension, value: nextValue },
          },
          updateMask: { paths: ['spec.value'] },
          lock: true,
        });
        if (updated.object) {
          latestLimit.current = updated.object;
        }
      } else {
        const created = await createLimit.mutateAsync({
          object: {
            metadata: { name: quotaResourceName(dimension), tenant, project },
            spec: { dimension, value: nextValue, scope: QuotaScope.PROJECT },
          },
        });
        if (created.object) {
          latestLimit.current = created.object;
        }
      }
    } catch (caught) {
      setSaveError(getErrorMessage(caught));
      // The server may know a tighter ceiling or a newer version than this view.
      await invalidate(QuotaLimits);
      await invalidate(QuotaUsage);
    } finally {
      busy.current = false;
      const pending = queued.current;
      queued.current = undefined;
      if (pending !== undefined) {
        void persist(pending);
      }
    }
  };

  const schedule = (next: string) => {
    setValue(next);
    setSaveError(undefined);
    if (timer.current !== undefined) {
      clearTimeout(timer.current);
    }
    timer.current = setTimeout(() => {
      void persist(next);
    }, SAVE_DEBOUNCE_MS);
  };

  const adjust = (delta: bigint) => {
    if (isDisabled) {
      return;
    }
    const current = value === '' ? max : BigInt(value);
    schedule(clamp(current + delta).toString());
  };

  const current = value === '' ? undefined : BigInt(value);
  // The ceiling is only how high the input may go; usage is measured against
  // the project's own limit, or the ceiling when the project inherits it.
  const effectiveLimit = ownLimit?.spec?.value ?? max;

  return (
    <Stack>
      <StackItem>
        <Content component="p">
          {t('{{used}} used / limit {{limit}}', {
            used: usage.toString(),
            limit: effectiveLimit.toString(),
          })}
        </Content>
      </StackItem>
      <StackItem>
        <Flex
          spaceItems={{ default: 'spaceItemsXs' }}
          alignItems={{ default: 'alignItemsCenter' }}
          flexWrap={{ default: 'nowrap' }}
        >
          <FlexItem>
            <Button
              variant="control"
              size="sm"
              icon={<MinusIcon />}
              aria-label={t('Decrease {{dimension}} limit for {{project}}', {
                dimension: label,
                project,
              })}
              isDisabled={isDisabled || (current ?? max) <= 0n}
              onClick={() => adjust(-1n)}
            />
          </FlexItem>
          <FlexItem>
            <TextInput
              type="text"
              inputMode="numeric"
              size={8}
              value={value}
              placeholder={t('Inherit')}
              isDisabled={isDisabled}
              aria-label={t('{{dimension}} limit for {{project}}', {
                dimension: label,
                project,
              })}
              onChange={(_event, next) => {
                if (isDisabled) {
                  return;
                }
                const digits = next.replace(/[^0-9]/g, '');
                schedule(digits === '' ? '' : clamp(BigInt(digits)).toString());
              }}
              onBlur={() => {
                if (isDisabled || value !== '' || !ownLimit) {
                  return;
                }
                if (timer.current !== undefined) {
                  clearTimeout(timer.current);
                }
                setValue(savedValue);
                setSaveError(undefined);
              }}
            />
          </FlexItem>
          <FlexItem>
            <Button
              variant="control"
              size="sm"
              icon={<PlusIcon />}
              aria-label={t('Increase {{dimension}} limit for {{project}}', {
                dimension: label,
                project,
              })}
              isDisabled={isDisabled || (current !== undefined && current >= max)}
              onClick={() => adjust(1n)}
            />
          </FlexItem>
        </Flex>
      </StackItem>
      {isSaving ? (
        <StackItem>
          <Content component="small" aria-live="polite">
            {t('Saving…')}
          </Content>
        </StackItem>
      ) : null}
      {saveError ? (
        <StackItem>
          <Content component="small" aria-live="polite">
            {t('Could not save: {{error}}', { error: saveError })}
          </Content>
        </StackItem>
      ) : null}
    </Stack>
  );
};

const LEADING_DIMENSIONS = [VCPU_DIMENSION, MEMORY_DIMENSION];

/**
 * One table for every project of a tenant. Each quota column is a stepper for
 * the project's own limit; blank means the project inherits its ceiling.
 */
const QuotaProjectsTable = ({ tenant, projects, ceilingsFor }: QuotaProjectsTableProps) => {
  const { t } = useTranslation();
  const enabledServices = useEnabledQuotaServices();
  const { data: limitsData, error: limitsError, isPlaceholderData } = useQuotaLimits(tenant);
  const { data: usage } = useQuotaUsage(tenant);
  // Editing before the limit list resolves would create duplicates of existing limits.
  const canEdit = limitsData !== undefined && !limitsError && !isPlaceholderData;

  const ownLimits = useMemo(
    () =>
      (limitsData?.items ?? []).filter(
        (limit) =>
          (limit.metadata?.project ?? '') !== '' && limit.spec?.scope === QuotaScope.PROJECT,
      ),
    [limitsData?.items],
  );

  const ownLimitsByProject = useMemo(() => {
    const byProject = new Map<string, Map<string, QuotaLimit>>();
    for (const limit of ownLimits) {
      const project = limit.metadata?.project ?? '';
      const dimension = limit.spec?.dimension ?? '';
      const entries = byProject.get(project) ?? new Map<string, QuotaLimit>();
      entries.set(dimension, limit);
      byProject.set(project, entries);
    }
    return byProject;
  }, [ownLimits]);

  const tenantCeilings = useMemo(
    () =>
      new Map((usage?.dimensions ?? []).map((dimension) => [dimension.dimension, dimension.limit])),
    [usage?.dimensions],
  );

  const usageProjects = usage?.projects ?? projects;

  const ceilingsByProject = useMemo(() => {
    const result = new Map<string, ReadonlyMap<string, bigint>>();
    for (const project of projects) {
      if (ceilingsFor) {
        result.set(
          project.project,
          new Map(ceilingsFor(project.project).map((entry) => [entry.dimension, entry.limit])),
        );
        continue;
      }
      const ceilings = new Map(tenantCeilings);
      const segments = project.project.split('.');
      for (let index = 1; index < segments.length; index += 1) {
        const ancestorName = segments.slice(0, index).join('.');
        const ancestor = usageProjects.find((candidate) => candidate.project === ancestorName);
        for (const dimension of ancestor?.dimensions ?? []) {
          const current = ceilings.get(dimension.dimension);
          if (current === undefined) {
            continue;
          }
          if (dimension.limit < current) {
            ceilings.set(dimension.dimension, dimension.limit);
          }
        }
      }
      result.set(project.project, ceilings);
    }
    return result;
  }, [ceilingsFor, projects, tenantCeilings, usageProjects]);

  const extraDimensions = useMemo(() => {
    const ids = new Set<string>();
    for (const project of projects) {
      for (const dimension of project.dimensions) {
        ids.add(dimension.dimension);
      }
    }
    for (const limit of ownLimits) {
      if (limit.spec?.dimension) {
        ids.add(limit.spec.dimension);
      }
    }
    return describeQuotaDimensions(
      [...ids].filter(
        (id) =>
          isQuotaDimensionEnabled(id, enabledServices) &&
          id !== IMAGES_DIMENSION &&
          !LEADING_DIMENSIONS.includes(id) &&
          !id.startsWith(GPU_DIMENSION_PREFIX),
      ),
    );
  }, [enabledServices, ownLimits, projects]);

  const showComputeColumns = isQuotaDimensionEnabled(VCPU_DIMENSION, enabledServices);

  const orderedProjects = useMemo(() => treeOrder(projects), [projects]);

  const renderDimensionCell = (
    project: QuotaUsageProject,
    info: QuotaDimensionInfo,
    headerLabel: string,
  ) => {
    const dimensions = new Map(
      project.dimensions.map((dimension) => [dimension.dimension, dimension]),
    );
    const usageDimension = dimensions.get(info.id);
    const ownLimit = ownLimitsByProject.get(project.project)?.get(info.id);
    const ceiling = ceilingsByProject.get(project.project)?.get(info.id);
    if (usageDimension === undefined && ownLimit === undefined && ceiling === undefined) {
      return (
        <Td key={info.id} dataLabel={headerLabel}>
          <Content component="p">{t('—')}</Content>
        </Td>
      );
    }
    return (
      <Td key={info.id} dataLabel={headerLabel}>
        <QuotaCell
          tenant={tenant}
          project={project.project}
          dimension={info.id}
          label={info.label}
          usage={usageDimension?.usage ?? 0n}
          max={ceiling ?? usageDimension?.limit ?? ownLimit?.spec?.value ?? 0n}
          ownLimit={ownLimit}
          isDisabled={!canEdit}
        />
      </Td>
    );
  };

  const renderGpuCell = (project: QuotaUsageProject) => {
    const dimensions = new Map(
      project.dimensions.map((dimension) => [dimension.dimension, dimension]),
    );
    const ceilings = ceilingsByProject.get(project.project);
    const ownLimitsForProject = ownLimitsByProject.get(project.project);
    const ids = new Set<string>();
    for (const id of dimensions.keys()) {
      if (id.startsWith(GPU_DIMENSION_PREFIX)) {
        ids.add(id);
      }
    }
    for (const id of ceilings?.keys() ?? []) {
      if (id.startsWith(GPU_DIMENSION_PREFIX)) {
        ids.add(id);
      }
    }
    for (const id of ownLimitsForProject?.keys() ?? []) {
      if (id.startsWith(GPU_DIMENSION_PREFIX)) {
        ids.add(id);
      }
    }
    if (ids.size === 0) {
      return (
        <Td dataLabel={t('GPUs')}>
          <Content component="p">{t('—')}</Content>
        </Td>
      );
    }
    const models = [...ids].sort().map((id) => {
      const usage = dimensions.get(id)?.usage ?? 0n;
      const max =
        ceilings?.get(id) ??
        dimensions.get(id)?.limit ??
        ownLimitsForProject?.get(id)?.spec?.value ??
        0n;
      return { id, usage, max };
    });
    const totalUsage = models.reduce((total, model) => total + model.usage, 0n);
    const totalMax = models.reduce((total, model) => total + model.max, 0n);
    return (
      <Td dataLabel={t('GPUs')}>
        <Stack>
          <StackItem>
            <Content component="p">
              {t('{{used}} used / limit {{limit}}', {
                used: totalUsage.toString(),
                limit: totalMax.toString(),
              })}
            </Content>
          </StackItem>
          <StackItem>
            <Content component="small">
              {models
                .map(
                  (model) =>
                    `${gpuModelName(model.id)}: ${model.usage.toString()}/${model.max.toString()}`,
                )
                .join(' · ')}
            </Content>
          </StackItem>
        </Stack>
      </Td>
    );
  };

  return (
    <Stack hasGutter>
      {limitsError ? (
        <StackItem>
          <Content component="p">
            {t('Failed to load project quota limits: {{error}}', {
              error: getErrorMessage(limitsError),
            })}
          </Content>
        </StackItem>
      ) : null}
      <StackItem>
        {/* PatternFly has no overflow utility; the table scrolls sideways when wide. */}
        <div
          role="region"
          aria-label={t('Project quotas')}
          tabIndex={0}
          style={{ overflowX: 'auto' }}
        >
          <Table aria-label={t('Project quotas')} variant="compact" borders>
            <Thead>
              <Tr>
                <Th>{t('Project')}</Th>
                <Th>{t('Status')}</Th>
                {showComputeColumns ? <Th>{t('vCPU')}</Th> : null}
                {showComputeColumns ? <Th>{t('Memory')}</Th> : null}
                {showComputeColumns ? <Th>{t('GPUs')}</Th> : null}
                <Th>{t('Images')}</Th>
                {extraDimensions.map((info) => (
                  <Th key={info.id}>{info.label}</Th>
                ))}
              </Tr>
            </Thead>
            <Tbody>
              {orderedProjects.map((project) => {
                const status = projectStatus(
                  project.dimensions.filter((dimension) =>
                    isQuotaDimensionEnabled(dimension.dimension, enabledServices),
                  ),
                );
                const depth = project.project.split('.').length - 1;
                const parent = parentOf(project.project);
                return (
                  <Tr key={project.project}>
                    <Td dataLabel={t('Project')}>
                      <Stack>
                        <StackItem>
                          <Content component="p">
                            {depth > 0 ? '— '.repeat(depth) : null}
                            <strong>{project.project}</strong>
                          </Content>
                        </StackItem>
                        {parent !== undefined ? (
                          <StackItem>
                            <Content component="small">
                              {t('Parent: {{parent}}', { parent })}
                            </Content>
                          </StackItem>
                        ) : null}
                      </Stack>
                    </Td>
                    <Td dataLabel={t('Status')}>
                      <Label color={STATUS_COLOR[status]} isCompact>
                        {statusLabel(t, status)}
                      </Label>
                    </Td>
                    {showComputeColumns
                      ? renderDimensionCell(
                          project,
                          describeQuotaDimension(VCPU_DIMENSION),
                          t('vCPU'),
                        )
                      : null}
                    {showComputeColumns
                      ? renderDimensionCell(
                          project,
                          describeQuotaDimension(MEMORY_DIMENSION),
                          t('Memory'),
                        )
                      : null}
                    {showComputeColumns ? renderGpuCell(project) : null}
                    {renderDimensionCell(
                      project,
                      describeQuotaDimension(IMAGES_DIMENSION),
                      t('Images'),
                    )}
                    {extraDimensions.map((info) => renderDimensionCell(project, info, info.label))}
                  </Tr>
                );
              })}
            </Tbody>
          </Table>
        </div>
      </StackItem>
    </Stack>
  );
};

export default QuotaProjectsTable;
