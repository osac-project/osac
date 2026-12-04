import { BillingProviderState } from '@osac/types/private';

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

export const useTenantBilling = () => {
  const { t } = useTranslation();
  const status = useBillingProviderStatus();
  const configured = isBillingProviderConfigured(status.data?.state);
  const isProviderUnavailable = status.data?.state === BillingProviderState.UNAVAILABLE;
  const accounts = useBillingAccounts({}, { enabled: configured });
  const assignments = useTenantBillingAssignments({}, { enabled: configured });
  const providerKey = status.data?.providerKey;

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
    assignmentsIsLoading: configured && assignments.isLoading,
    listError: accounts.error ?? assignments.error,
    isLoading: configured && (accounts.isLoading || assignments.isLoading),
    refetchAccounts: accounts.refetch,
    refetchAssignments: assignments.refetch,
  };
};

export type TenantBilling = ReturnType<typeof useTenantBilling>;
