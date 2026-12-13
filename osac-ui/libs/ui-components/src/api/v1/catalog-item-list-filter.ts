import type {
  BareMetalInstanceCatalogItem,
  ClusterCatalogItem,
  ComputeInstanceCatalogItem,
} from '@osac/types';

import { type CatalogPublishedFilter } from '../../components/catalog/catalogItemDisplay';
import { type CelFilter, cel } from '../cel';

export type CatalogListFilterCriteria = {
  search?: string;
  published?: CatalogPublishedFilter;
  tenants?: string[];
};

export type CatalogListResource =
  | BareMetalInstanceCatalogItem
  | ClusterCatalogItem
  | ComputeInstanceCatalogItem;

const GLOBAL_TENANT = 'shared';

export const buildCatalogListFilter = (
  criteria: CatalogListFilterCriteria,
): CelFilter<CatalogListResource> | undefined => {
  const search = criteria.search?.trim();
  const published = criteria.published ? criteria.published === 'published' : undefined;
  const hasCriteria = Boolean(search || published !== undefined || criteria.tenants?.length);

  if (!hasCriteria) {
    return undefined;
  }

  return cel<CatalogListResource>((filter) => {
    const clauses: CelFilter<CatalogListResource>[] = [];

    if (search) {
      clauses.push(
        filter.or(
          filter.field('metadata.name').contains(search),
          filter.field('title').contains(search),
        ),
      );
    }

    if (published !== undefined) {
      clauses.push(filter.field('published').equals(published));
    }

    if (criteria.tenants?.length) {
      const tenants = [GLOBAL_TENANT, ...criteria.tenants];
      clauses.push(filter.field('metadata.tenant').isIn(tenants));
    }

    return filter.and(...clauses);
  });
};
