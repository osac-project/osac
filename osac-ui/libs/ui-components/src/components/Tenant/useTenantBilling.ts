import {
  BillingAccounts,
  BillingProviderState,
  BillingProviderStatuses,
  type TenantBillingAssignment,
  TenantBillingAssignments,
} from '@osac/types/private';

import { cel } from '../../api/cel';
import { useGetResource, useListResource } from '../../api/use-resource';
import { usePermissions } from '../../hooks/use-permissions';
import { useTranslation } from '../../hooks/useTranslation';
import { getErrorMessage } from '../../utils/error';
import { BILLING_ACCOUNT_LIST_FILTER } from '../Billing/billingAccount';
import { billingProviderDisplayName } from '../Billing/billingProvider';

export const useTenantBilling = (tenantId?: string) => {
  const { t } = useTranslation();
  const { allowed } = usePermissions(BillingProviderStatuses, 'get');
  const status = useGetResource(BillingProviderStatuses, {}, { enabled: allowed });
  const providerStatus = allowed ? status.data?.object : undefined;
  const configured =
    allowed &&
    providerStatus !== undefined &&
    providerStatus.state !== BillingProviderState.NOT_CONFIGURED;
  const isProviderUnavailable = providerStatus?.state === BillingProviderState.UNAVAILABLE;
  const accounts = useListResource(
    BillingAccounts,
    { filter: BILLING_ACCOUNT_LIST_FILTER },
    { enabled: configured },
  );
  // Details pages scope assignments; list pages use the first page for status and filtering.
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
  const accountsError = allowed ? accounts.error : null;
  const assignmentsError = allowed ? assignments.error : null;
  const listError =
    accountsError && assignmentsError
      ? new Error([getErrorMessage(accountsError), getErrorMessage(assignmentsError)].join('; '))
      : (accountsError ?? assignmentsError);

  return {
    configured,
    isProviderUnavailable,
    providerState: allowed ? providerStatus?.state : BillingProviderState.NOT_CONFIGURED,
    providerStatusAllowed: allowed,
    providerStatusIsLoading: allowed && status.isLoading,
    providerStatusError: allowed ? status.error : null,
    providerName: providerKey ? billingProviderDisplayName(providerKey) : t('billing provider'),
    accounts: allowed ? accounts.data?.items : undefined,
    assignments: allowed ? assignments.data?.items : undefined,
    accountsError,
    assignmentsError,
    accountsIsLoading: configured && accounts.isLoading,
    assignmentsIsLoading: configured && assignmentsLoading,
    listError,
    isLoading: configured && (accounts.isLoading || assignmentsLoading),
    refetchAccounts: accounts.refetch,
    refetchAssignments: assignments.refetch,
  };
};

export type TenantBilling = ReturnType<typeof useTenantBilling>;
