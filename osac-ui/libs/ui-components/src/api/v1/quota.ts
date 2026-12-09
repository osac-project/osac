import { useMemo } from 'react';

import {
  QuotaDefaultLimits,
  type QuotaLimit,
  type QuotaLimitRequest,
  QuotaLimitRequestState,
  QuotaLimitRequests,
  QuotaLimits,
  QuotaScope,
  type QuotaThreshold,
  QuotaThresholds,
  QuotaUsage,
  ServiceTier,
} from '@osac/types';
import {
  filterQuotaDimensions,
  quotaDimensionCatalog,
} from '@osac/ui-components/components/Quota/quotaDimensions';
import { useSession } from '@osac/ui-components/hooks/use-session';

import { cel } from '../cel';
import {
  useCreateResource,
  useDeleteResource,
  useGetResource,
  useInvalidateServiceQueries,
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '../use-resource';

/** Usage report for one tenant. The report carries the tenant and its projects. */
export const useQuotaUsage = (tenant: string) =>
  useGetResource(
    QuotaUsage,
    { tenant },
    {
      enabled: tenant !== '',
      select: (response) => response.report,
    },
  );

export const quotaLimitsFilter = (tenant: string, project?: string) =>
  cel<QuotaLimit>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      project !== undefined ? filter.field('metadata.project').equals(project) : undefined,
    ),
  );

export const useQuotaLimits = (tenant: string, project?: string) =>
  useListAllResources(QuotaLimits, quotaLimitsFilter(tenant, project), {
    enabled: tenant !== '',
  });

/**
 * The platform default limits. Only the provider tenant view needs them, so
 * the project view disables the query instead of reading state it cannot use.
 */
export const useQuotaDefaults = (options: { enabled?: boolean } = {}) =>
  useListAllResources(QuotaDefaultLimits, undefined, options);

/**
 * The dimension catalog the quota tables and dialogs offer, limited to the
 * service tiers this deployment enables. It is a static catalog: the tables
 * add every dimension that already has quota state, so the pages never load
 * instance types, storage tiers or bare metal types just to render.
 */
export const useQuotaDimensions = () => {
  const { enabledServices } = useSession();
  return useMemo(
    () => filterQuotaDimensions(quotaDimensionCatalog(), enabledServices),
    [enabledServices],
  );
};

/** The enabled service tiers, for filtering dimension ids that come from data. */
export const useEnabledQuotaServices = () => useSession().enabledServices;

export const quotaThresholdsFilter = (tenant: string, project?: string) =>
  cel<QuotaThreshold>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      project !== undefined ? filter.field('metadata.project').equals(project) : undefined,
    ),
  );

export const useQuotaThresholds = (tenant: string, project?: string) =>
  useListAllResources(QuotaThresholds, quotaThresholdsFilter(tenant, project), {
    enabled: tenant !== '',
  });

/** The dimension prefixes owned by a service tier, for query-level filtering. */
const TIER_PREFIXES: ReadonlyArray<[ServiceTier, string]> = [
  [ServiceTier.BMAAS, 'bare_metal.'],
  [ServiceTier.CAAS, 'caas.'],
  [ServiceTier.VMAAS, 'compute.'],
];

/** Requests for a disabled service tier stay out of every view and count. */
export const enabledQuotaLimitRequestsFilter = (
  tenant: string | undefined,
  enabledServices: readonly ServiceTier[],
) =>
  cel<QuotaLimitRequest>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      ...TIER_PREFIXES.filter(([tier]) => !enabledServices.includes(tier)).map(([, prefix]) =>
        filter.field('spec.dimension').notStartsWith(prefix),
      ),
    ),
  );

export const pendingQuotaLimitRequestsFilter = (
  tenant: string,
  enabledServices: readonly ServiceTier[],
) =>
  cel<QuotaLimitRequest>((filter) =>
    filter.and(
      filter.field('metadata.tenant').equals(tenant),
      filter.field('status.state').equals(QuotaLimitRequestState.PENDING),
      ...TIER_PREFIXES.filter(([tier]) => !enabledServices.includes(tier)).map(([, prefix]) =>
        filter.field('spec.dimension').notStartsWith(prefix),
      ),
    ),
  );

/**
 * The pending requests the tenant page needs for its badge and its request
 * dialog. The table owns its own paged query; this one stays small.
 */
export const usePendingQuotaLimitRequests = (tenant: string) => {
  const { enabledServices } = useSession();
  return useListResource(QuotaLimitRequests, {
    filter: pendingQuotaLimitRequestsFilter(tenant, enabledServices),
    limit: 100,
  });
};

const useInvalidateQuotaUsage = () => {
  const invalidate = useInvalidateServiceQueries();
  return () => invalidate(QuotaUsage);
};

export const useCreateQuotaLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useCreateResource(QuotaLimits, { onSuccess: invalidateUsage });
};

export const useUpdateQuotaLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useUpdateResource(QuotaLimits, { onSuccess: invalidateUsage });
};

export const useDeleteQuotaLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useDeleteResource(QuotaLimits, { onSuccess: invalidateUsage });
};

export const useCreateQuotaDefaultLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useCreateResource(QuotaDefaultLimits, { onSuccess: invalidateUsage });
};

export const useUpdateQuotaDefaultLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useUpdateResource(QuotaDefaultLimits, { onSuccess: invalidateUsage });
};

export const useDeleteQuotaDefaultLimit = () => {
  const invalidateUsage = useInvalidateQuotaUsage();
  return useDeleteResource(QuotaDefaultLimits, { onSuccess: invalidateUsage });
};

export const useCreateQuotaThreshold = () => useCreateResource(QuotaThresholds);
export const useUpdateQuotaThreshold = () => useUpdateResource(QuotaThresholds);

interface SaveTenantThresholdInput {
  tenant: string;
  dimension: string;
  percent: number;
  existing?: QuotaThreshold;
}

/** One create/update path for tenant thresholds, shared by the dialog and bulk apply. */
export const useSaveTenantThreshold = () => {
  const create = useCreateQuotaThreshold();
  const update = useUpdateQuotaThreshold();
  const save = async ({ tenant, dimension, percent, existing }: SaveTenantThresholdInput) => {
    if (existing) {
      await update.mutateAsync({
        object: {
          id: existing.id,
          metadata: {
            name: existing.metadata?.name,
            tenant,
            project: '',
            version: existing.metadata?.version,
          },
          spec: { dimension, percent, scope: QuotaScope.TENANT },
        },
        updateMask: { paths: ['spec.percent'] },
        lock: true,
      });
      return;
    }
    await create.mutateAsync({
      object: {
        metadata: { tenant, project: '' },
        spec: { dimension, percent, scope: QuotaScope.TENANT },
      },
    });
  };
  return { save, isSaving: create.isPending || update.isPending };
};
export const useDeleteQuotaThreshold = () => useDeleteResource(QuotaThresholds);

export const useCreateQuotaLimitRequest = () => useCreateResource(QuotaLimitRequests);
export const useUpdateQuotaLimitRequest = () => {
  const invalidate = useInvalidateServiceQueries();
  return useUpdateResource(QuotaLimitRequests, {
    onSuccess: async () => {
      await invalidate(QuotaLimits);
      await invalidate(QuotaUsage);
    },
  });
};
export const useDeleteQuotaLimitRequest = () => useDeleteResource(QuotaLimitRequests);
