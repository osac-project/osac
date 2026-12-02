import type { TFunction } from 'i18next';

import { ComputeInstance, ComputeInstanceState } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';
import { resolveVmStatus } from '@osac/ui-components/VmStatusLabel';

export type VmPowerStateFilter =
  | 'starting'
  | 'running'
  | 'failed'
  | 'deleting'
  | 'stopping'
  | 'stopped'
  | 'paused';

export const VM_POWER_STATE_FILTERS: readonly VmPowerStateFilter[] = [
  'starting',
  'running',
  'failed',
  'deleting',
  'stopping',
  'stopped',
  'paused',
];

const POWER_STATE_TO_INSTANCE_STATE: Record<VmPowerStateFilter, ComputeInstanceState> = {
  starting: ComputeInstanceState.STARTING,
  running: ComputeInstanceState.RUNNING,
  failed: ComputeInstanceState.FAILED,
  deleting: ComputeInstanceState.DELETING,
  stopping: ComputeInstanceState.STOPPING,
  stopped: ComputeInstanceState.STOPPED,
  paused: ComputeInstanceState.PAUSED,
};

export const isVmPowerStateFilter = (value: string): value is VmPowerStateFilter =>
  (VM_POWER_STATE_FILTERS as readonly string[]).includes(value);

export const vmPowerStateFilterLabel = (filter: VmPowerStateFilter, t: TFunction): string => {
  switch (filter) {
    case 'starting':
      return resolveVmStatus(ComputeInstanceState.STARTING, t).text;
    case 'running':
      return resolveVmStatus(ComputeInstanceState.RUNNING, t).text;
    case 'failed':
      return resolveVmStatus(ComputeInstanceState.FAILED, t).text;
    case 'deleting':
      return resolveVmStatus(ComputeInstanceState.DELETING, t).text;
    case 'stopping':
      return resolveVmStatus(ComputeInstanceState.STOPPING, t).text;
    case 'stopped':
      return resolveVmStatus(ComputeInstanceState.STOPPED, t).text;
    case 'paused':
      return resolveVmStatus(ComputeInstanceState.PAUSED, t).text;
  }
};

export type VmListFilterCriteria = {
  search?: string;
  powerStates?: VmPowerStateFilter[];
  instanceTypes?: string[];
  diskImages: string[];
};

export const buildVmListFilter = (
  projectFilter: CelFilter<ComputeInstance> | undefined,
  criteria: VmListFilterCriteria,
): CelFilter<ComputeInstance> | undefined => {
  const search = criteria.search?.trim();
  const hasCriteria = Boolean(
    search ||
    criteria.powerStates?.length ||
    criteria.instanceTypes?.length ||
    criteria.diskImages.length,
  );

  if (!hasCriteria) {
    return projectFilter;
  }

  return cel<ComputeInstance>((filter) => {
    const clauses: CelFilter<ComputeInstance>[] = [];

    if (search) {
      clauses.push(
        filter.or(
          filter.field('metadata.name').contains(search),
          filter.field('id').contains(search),
        ),
      );
    }

    if (criteria.powerStates?.length) {
      clauses.push(
        filter
          .field('status.state')
          .isIn(
            criteria.powerStates.map((powerState) => POWER_STATE_TO_INSTANCE_STATE[powerState]),
          ),
      );
    }

    if (criteria.instanceTypes?.length) {
      clauses.push(filter.field('spec.instanceType.name').isIn(criteria.instanceTypes));
    }

    if (criteria.diskImages?.length) {
      clauses.push(filter.field('spec.diskImage.name').isIn(criteria.diskImages));
    }

    return filter.and(projectFilter, ...clauses);
  });
};
