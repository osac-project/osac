import { useCallback } from 'react';
import type { MessageInitShape } from '@bufbuild/protobuf';

import {
  BillingAccounts,
  BillingProviderStatuses,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
} from '@osac/types/private';

import { validBillingAccounts } from '../Tenant/billing-account';
import { type ListParams } from '../../api/types';
import {
  useCreateResource,
  useGetResource,
  useInvalidateServiceQueries,
  useListAllResources,
  useUpdateResource,
} from '../../api/use-resource';

type TenantBillingAssignmentInit = MessageInitShape<typeof TenantBillingAssignmentSchema>;

const TENANT_BILLING_ASSIGNMENT_UPDATE_MASK = ['spec.billing_account'];

const tenantBillingAssignmentUpdateRequest = (object: TenantBillingAssignmentInit) => ({
  object,
  updateMask: { paths: [...TENANT_BILLING_ASSIGNMENT_UPDATE_MASK] },
});

export const useBillingProviderStatus = (options: { enabled?: boolean } = {}) => {
  const query = useGetResource(
    BillingProviderStatuses,
    {},
    {
      enabled: options.enabled ?? true,
      refetchInterval: false,
    },
  );
  return { ...query, data: query.data?.object };
};

export const useBillingAccounts = (
  params: ListParams = {},
  options: { enabled?: boolean } = {},
) => {
  const query = useListAllResources(BillingAccounts, params.filter, {
    enabled: options.enabled ?? true,
    refetchInterval: false,
  });
  return { ...query, data: query.data?.items && validBillingAccounts(query.data.items) };
};

export const useTenantBillingAssignments = (
  params: ListParams = {},
  options: { enabled?: boolean } = {},
) => {
  const query = useListAllResources(TenantBillingAssignments, params.filter, {
    enabled: options.enabled ?? true,
    refetchInterval: false,
  });
  return { ...query, data: query.data?.items };
};

export const useCreateTenantBillingAssignment = () => {
  const invalidateServiceQueries = useInvalidateServiceQueries();
  const create = useCreateResource(TenantBillingAssignments, {
    onSuccess: () => invalidateServiceQueries(BillingAccounts),
  });
  const { mutate, mutateAsync } = create;
  return {
    ...create,
    mutate: useCallback((object: TenantBillingAssignmentInit) => mutate({ object }), [mutate]),
    mutateAsync: useCallback(
      (object: TenantBillingAssignmentInit) => mutateAsync({ object }),
      [mutateAsync],
    ),
  };
};

export const useUpdateTenantBillingAssignment = () => {
  const invalidateServiceQueries = useInvalidateServiceQueries();
  const update = useUpdateResource(TenantBillingAssignments, {
    onSuccess: () => invalidateServiceQueries(BillingAccounts),
  });
  const { mutate, mutateAsync } = update;
  return {
    ...update,
    mutate: useCallback(
      (object: TenantBillingAssignmentInit) => mutate(tenantBillingAssignmentUpdateRequest(object)),
      [mutate],
    ),
    mutateAsync: useCallback(
      (object: TenantBillingAssignmentInit) =>
        mutateAsync(tenantBillingAssignmentUpdateRequest(object)),
      [mutateAsync],
    ),
  };
};
