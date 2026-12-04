import { BillingProviderState, TenantState } from '@osac/types/private';

import { tenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';

export type TenantActivationStatus = 'active' | 'pending' | 'failed' | 'loading';

export type TenantActivationBilling = Pick<
  TenantBilling,
  | 'providerState'
  | 'providerStatusIsLoading'
  | 'providerStatusError'
  | 'isLoading'
  | 'listError'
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

  if (billing.providerStatusIsLoading) {
    return 'loading';
  }

  if (
    billing.providerStatusError ||
    billing.providerState !== BillingProviderState.AVAILABLE ||
    billing.listError
  ) {
    return 'active';
  }

  if (billing.isLoading) {
    return 'loading';
  }

  if (!billing.accounts || !billing.assignments) {
    return 'active';
  }

  return tenantBillingState(tenantId, billing).kind === 'connected' ? 'active' : 'pending';
};
