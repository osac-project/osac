import {
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatuses,
  type TenantBillingAssignment,
  TenantBillingAssignments,
} from '@osac/types/private';

import { cel } from '../../api/cel';
import { useGetResource, useListResource } from '../../api/use-resource';
import { useTranslation } from '../../hooks/useTranslation';
import { BILLING_ACCOUNT_LIST_FILTER } from '../Billing/billingAccount';
import { billingProviderDisplayName } from '../Billing/billingProvider';

export const useTenantBilling = (tenantId?: string) => {
  const { t } = useTranslation();
  const status = useGetResource(BillingProviderStatuses, {});
  const providerStatus = status.data?.object;
  const configured =
    providerStatus !== undefined && providerStatus.state !== BillingProviderState.NOT_CONFIGURED;
  const isProviderUnavailable = providerStatus?.state === BillingProviderState.UNAVAILABLE;
  const accounts = useListResource(
    BillingAccounts,
    { filter: BILLING_ACCOUNT_LIST_FILTER },
    { enabled: configured },
  );
  // Details pages read only their tenant's assignments; list pages need them all for status and filtering.
  const assignmentFilter = tenantId
    ? cel<TenantBillingAssignment>((builder) => builder.field('metadata.tenant').equals(tenantId))
    : undefined;
  const assignments = useListResource(
    TenantBillingAssignments,
    { filter: assignmentFilter },
    { enabled: configured },
  );
  const providerKey = providerStatus?.providerKey;
  // Details routes reuse one component instance across tenant ids, so the assignment query key
  // changes under a keepPreviousData query: it surfaces the previous tenant's items as placeholder
  // data while the new tenant is fetched. Placeholder results are not complete for this tenant.
  const assignmentsLoading = assignments.isLoading || assignments.isPlaceholderData;

  return {
    configured,
    isProviderUnavailable,
    providerState: providerStatus?.state,
    providerStatusIsLoading: status.isLoading,
    providerStatusError: status.error,
    providerName: providerKey ? billingProviderDisplayName(providerKey) : t('billing provider'),
    accounts: accounts.data?.items,
    assignments: assignments.data?.items,
    accountsError: accounts.error,
    assignmentsError: assignments.error,
    accountsIsLoading: configured && accounts.isLoading,
    assignmentsIsLoading: configured && assignmentsLoading,
    listError: accounts.error ?? assignments.error,
    isLoading: configured && (accounts.isLoading || assignmentsLoading),
    refetchAccounts: accounts.refetch,
    refetchAssignments: assignments.refetch,
  };
};

export type TenantBilling = ReturnType<typeof useTenantBilling>;
