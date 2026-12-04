import { BillingProviderState, TenantState } from '@osac/types/private';

import { currentTenantAssignment, tenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';
import { isBillingProviderConfigured } from '../../api/v1/billing-provider';

export type TenantActivationStatus = 'active' | 'pending' | 'failed' | 'loading';

export type TenantActivationBilling = Pick<
  TenantBilling,
  | 'providerState'
  | 'providerStatusIsLoading'
  | 'providerStatusError'
  | 'accountsIsLoading'
  | 'accountsError'
  | 'assignmentsIsLoading'
  | 'assignmentsError'
  | 'accounts'
  | 'assignments'
>;

export const deriveTenantActivationStatus = (
  tenantId: string,
  state: TenantState | undefined,
  billing: TenantActivationBilling,
): TenantActivationStatus => {
  if (state === TenantState.FAILED) {
    return 'failed';
  }

  if (state !== TenantState.SYNCED) {
    return 'pending';
  }

  if (billing.providerStatusIsLoading || billing.providerStatusError) {
    return 'loading';
  }

  if (billing.providerState === BillingProviderState.NOT_CONFIGURED) {
    return 'active';
  }

  if (!isBillingProviderConfigured(billing.providerState)) {
    return 'loading';
  }

  if (billing.assignmentsIsLoading || billing.assignmentsError || !billing.assignments) {
    return 'loading';
  }

  if (!currentTenantAssignment(tenantId, billing.assignments)) {
    return 'pending';
  }

  if (billing.accountsIsLoading || billing.accountsError || !billing.accounts) {
    return 'loading';
  }

  return tenantBillingState(tenantId, billing).kind === 'connected' ? 'active' : 'pending';
};
