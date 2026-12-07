import { useMemo } from 'react';

import {
  BareMetalInstanceTypes,
  InstanceTypes,
  QuotaDefaultLimits,
  type QuotaLimit,
  type QuotaLimitRequest,
  QuotaLimitRequests,
  QuotaLimits,
  type QuotaThreshold,
  QuotaThresholds,
  QuotaUsage,
  StorageTiers,
} from '@osac/types';
import {
  describeQuotaDimensions,
  dynamicQuotaDimensions,
  quotaDimensionCatalog,
} from '@osac/ui-components/components/Quota/quotaDimensions';

import { cel } from '../cel';
import {
  useCreateResource,
  useDeleteResource,
  useGetResource,
  useInvalidateServiceQueries,
  useListAllResources,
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

export const useQuotaDefaults = () => useListAllResources(QuotaDefaultLimits);

export const useQuotaDimensionSources = () => {
  const storageTiers = useStorageTiers();
  const bareMetalInstanceTypes = useBareMetalInstanceTypes();
  const instanceTypes = useInstanceTypes();
  const dimensions = useMemo(() => {
    const dynamic = dynamicQuotaDimensions({
      storageTiers: storageTiers.data?.items,
      bareMetalInstanceTypes: bareMetalInstanceTypes.data?.items,
      instanceTypes: instanceTypes.data?.items,
    });
    return describeQuotaDimensions([
      ...quotaDimensionCatalog().map((dimension) => dimension.id),
      ...dynamic.map((dimension) => dimension.id),
    ]);
  }, [bareMetalInstanceTypes.data, instanceTypes.data, storageTiers.data]);
  return {
    dimensions,
    isLoading:
      storageTiers.isLoading || bareMetalInstanceTypes.isLoading || instanceTypes.isLoading,
    error: storageTiers.error ?? bareMetalInstanceTypes.error ?? instanceTypes.error,
  };
};

export const useStorageTiers = () => useListAllResources(StorageTiers);
export const useBareMetalInstanceTypes = () => useListAllResources(BareMetalInstanceTypes);
export const useInstanceTypes = () => useListAllResources(InstanceTypes);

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

export const quotaLimitRequestsFilter = (tenant?: string) =>
  cel<QuotaLimitRequest>((filter) =>
    tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
  );

export const useQuotaLimitRequests = (tenant?: string) =>
  useListAllResources(QuotaLimitRequests, quotaLimitRequestsFilter(tenant));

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
