import { BillingProviderState, TenantState } from '@osac/types/private';

import { currentTenantAssignment, tenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';

export type TenantActivationStatus =
  | 'active'
  | 'pending'
  | 'billing-setup'
  | 'failed'
  | 'loading'
  | 'error';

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

  if (billing.providerStatusError || billing.accountsError || billing.assignmentsError) {
    return 'error';
  }

  if (billing.providerStatusIsLoading) {
    return 'loading';
  }

  if (billing.providerState === BillingProviderState.NOT_CONFIGURED) {
    return 'active';
  }

  if (
    billing.providerState !== BillingProviderState.AVAILABLE &&
    billing.providerState !== BillingProviderState.UNAVAILABLE
  ) {
    return 'loading';
  }

  if (billing.assignmentsIsLoading || !billing.assignments) {
    return 'loading';
  }

  if (!currentTenantAssignment(tenantId, billing.assignments)) {
    return 'billing-setup';
  }

  if (billing.accountsIsLoading || !billing.accounts) {
    return 'loading';
  }

  return tenantBillingState(tenantId, billing).kind === 'connected' ? 'active' : 'pending';
};
