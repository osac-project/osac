import type { BareMetalInstance } from '@osac/types';
import { BareMetalInstanceState } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

import { type BareMetalPowerStateFilter } from '../bareMetalInstanceDisplay';

const POWER_STATE_TO_INSTANCE_STATE: Record<BareMetalPowerStateFilter, BareMetalInstanceState> = {
  running: BareMetalInstanceState.RUNNING,
  stopped: BareMetalInstanceState.STOPPED,
  provisioning: BareMetalInstanceState.PROVISIONING,
  starting: BareMetalInstanceState.STARTING,
  failing: BareMetalInstanceState.FAILED,
};

export type BareMetalListFilterCriteria = {
  search?: string;
  powerStates?: BareMetalPowerStateFilter[];
  instanceTypes?: string[];
  diskImages?: string[];
};

export const buildBareMetalListFilter = (
  projectFilter: CelFilter<BareMetalInstance> | undefined,
  criteria: BareMetalListFilterCriteria,
): CelFilter<BareMetalInstance> | undefined => {
  const search = criteria.search?.trim();
  const hasCriteria = Boolean(
    search ||
    criteria.powerStates?.length ||
    criteria.instanceTypes?.length ||
    criteria.diskImages?.length,
  );

  if (!hasCriteria) {
    return projectFilter;
  }

  return cel<BareMetalInstance>((filter) => {
    const clauses: CelFilter<BareMetalInstance>[] = [];

    if (search) {
      clauses.push(
        filter.or(
          filter.field('metadata.name').contains(search),
          filter.field('id').contains(search),
        ),
      );
    }

    if (criteria.powerStates?.length) {
      const powerStates = criteria.powerStates.map((state) => POWER_STATE_TO_INSTANCE_STATE[state]);
      clauses.push(filter.field('status.state').isIn(powerStates));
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
