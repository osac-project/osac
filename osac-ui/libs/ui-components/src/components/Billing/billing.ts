import { useCallback } from 'react';
import type { MessageInitShape } from '@bufbuild/protobuf';

import {
  BillingAccounts,
  TenantBillingAssignmentSchema,
  TenantBillingAssignments,
} from '@osac/types/private';

import {
  useCreateResource,
  useInvalidateServiceQueries,
  useUpdateResource,
} from '../../api/use-resource';

type TenantBillingAssignmentInit = MessageInitShape<typeof TenantBillingAssignmentSchema>;

const TENANT_BILLING_ASSIGNMENT_UPDATE_MASK = ['spec.billing_account'];

const tenantBillingAssignmentUpdateRequest = (object: TenantBillingAssignmentInit) => ({
  object,
  updateMask: { paths: [...TENANT_BILLING_ASSIGNMENT_UPDATE_MASK] },
});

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
