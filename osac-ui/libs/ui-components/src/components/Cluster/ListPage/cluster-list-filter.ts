import { AddOnOperatorInstallState, type Cluster } from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

import { type ClusterStatusFilterValues, clusterStatusFilterToState } from './clusterDisplay';

export type ClusterListFilterCriteria = {
  search?: string;
  status?: ClusterStatusFilterValues[];
  observedVersions?: readonly string[];
  operatorFailuresOnly?: boolean;
  tenant?: string;
  catalogItemIds?: readonly string[];
};

export const buildClusterListFilter = (
  projectFilter: CelFilter<Cluster> | undefined,
  criteria: ClusterListFilterCriteria,
): CelFilter<Cluster> | undefined => {
  const search = criteria.search?.trim();
  const observedVersions = criteria.observedVersions;
  const hasCriteria = Boolean(
    search ||
    criteria.status ||
    observedVersions !== undefined ||
    criteria.operatorFailuresOnly ||
    criteria.tenant !== undefined ||
    criteria.catalogItemIds !== undefined,
  );

  if (!hasCriteria) {
    return projectFilter;
  }

  return cel<Cluster>((filter) => {
    const clauses: CelFilter<Cluster>[] = [];

    if (criteria.tenant !== undefined) {
      clauses.push(filter.field('metadata.tenant').equals(criteria.tenant));
    }

    if (criteria.catalogItemIds !== undefined) {
      clauses.push(filter.field('spec.catalogItem.id').isIn(criteria.catalogItemIds));
    }

    if (criteria.operatorFailuresOnly) {
      clauses.push(
        filter
          .field('status.addOnOperators')
          .some(
            (operator) => operator.field('state').equals(AddOnOperatorInstallState.FAILED),
            'operator',
          ),
      );
    }

    if (search) {
      clauses.push(
        filter.or(
          filter.field('metadata.name').contains(search),
          filter.field('id').contains(search),
        ),
      );
    }

    if (criteria.status?.length) {
      clauses.push(
        filter
          .field('status.state')
          .isIn(criteria.status.map((status) => clusterStatusFilterToState(status))),
      );
    }

    if (observedVersions !== undefined) {
      clauses.push(filter.field('status.observedVersion').isIn(observedVersions));
    }

    return filter.and(projectFilter, ...clauses);
  });
};
