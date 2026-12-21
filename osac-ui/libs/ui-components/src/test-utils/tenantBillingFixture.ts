import { BillingProviderState } from '@osac/types/private';

import type { TenantBilling } from '../components/Tenant/useTenantBilling';

const noopRefetch = () =>
  Promise.resolve({
    isError: false,
    error: null,
    data: { items: [] },
  });

/** Builds a complete TenantBilling value so component tests can override only what they exercise. */
export const makeTenantBilling = (overrides: Partial<TenantBilling> = {}): TenantBilling => ({
  configured: true,
  isProviderUnavailable: false,
  providerState: BillingProviderState.AVAILABLE,
  providerStatusAllowed: true,
  providerStatusIsLoading: false,
  providerStatusError: null,
  providerName: 'M360',
  accounts: [],
  assignments: [],
  accountsError: null,
  assignmentsError: null,
  accountsIsLoading: false,
  assignmentsIsLoading: false,
  listError: null,
  isLoading: false,
  refetchAccounts: noopRefetch as unknown as TenantBilling['refetchAccounts'],
  refetchAssignments: noopRefetch as unknown as TenantBilling['refetchAssignments'],
  ...overrides,
});
