import { BillingProviderState, type TenantBillingAssignment } from '@osac/types/private';

import { cel } from '../../api/cel';
import {
  useBillingAccounts,
  useBillingProviderStatus,
  useTenantBillingAssignments,
} from '../../api/v1/billing';
import {
  billingProviderDisplayName,
  isBillingProviderConfigured,
} from '../../api/v1/billing-provider';
import { useTranslation } from '../../hooks/useTranslation';

export const useTenantBilling = (tenantId?: string) => {
  const { t } = useTranslation();
  const status = useBillingProviderStatus();
  const configured = isBillingProviderConfigured(status.data?.state);
  const isProviderUnavailable = status.data?.state === BillingProviderState.UNAVAILABLE;
  const accounts = useBillingAccounts({}, { enabled: configured });
  // Details pages read only their tenant's assignments; list pages need them all for status and filtering.
  const assignmentFilter = tenantId
    ? cel<TenantBillingAssignment>((builder) => builder.field('metadata.tenant').equals(tenantId))
    : undefined;
  const assignments = useTenantBillingAssignments(
    { filter: assignmentFilter },
    { enabled: configured },
  );
  const providerKey = status.data?.providerKey;
  // Details routes reuse one component instance across tenant ids, so the assignment query key
  // changes under a keepPreviousData query: it surfaces the previous tenant's items as placeholder
  // data while the new tenant is fetched. Placeholder results are not complete for this tenant.
  const assignmentsLoading = assignments.isLoading || assignments.isPlaceholderData;

  return {
    configured,
    isProviderUnavailable,
    providerState: status.data?.state,
    providerStatusIsLoading: status.isLoading,
    providerStatusError: status.error,
    providerName: providerKey ? billingProviderDisplayName(providerKey) : t('billing provider'),
    accounts: accounts.data,
    assignments: assignments.data,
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
