import type { TFunction } from 'i18next';

import { BillingProviderState, type Tenant, TenantState } from '@osac/types/private';

import { tenantBillingState } from './tenantBilling';
import type { TenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';

type TenantSetupBilling = Pick<
  TenantBilling,
  | 'configured'
  | 'providerState'
  | 'providerStatusIsLoading'
  | 'providerStatusError'
  | 'isLoading'
  | 'listError'
  | 'accounts'
  | 'assignments'
>;

type TenantCreationTimestamp = NonNullable<Tenant['metadata']>['creationTimestamp'];
type TenantSetupBillingState = TenantBillingState | { kind: 'loading' } | { kind: 'error' };

export type TenantSetupStep =
  | { type: 'tenant-created'; timestamp?: TenantCreationTimestamp }
  | {
      type: 'billing-account';
      state: TenantSetupBillingState;
    }
  | {
      type: 'identity-provider';
      state?: TenantState;
      tenantName?: string;
    };

export const getTenantSetupSteps = (
  tenant: Tenant,
  billing: TenantSetupBilling,
  t: TFunction,
): TenantSetupStep[] => {
  const steps: TenantSetupStep[] = [
    { type: 'tenant-created', timestamp: tenant.metadata?.creationTimestamp },
  ];

  const showBillingStep =
    billing.configured ||
    billing.providerStatusIsLoading ||
    Boolean(billing.providerStatusError) ||
    (billing.providerState !== undefined &&
      billing.providerState !== BillingProviderState.NOT_CONFIGURED);

  if (showBillingStep) {
    let state: TenantSetupBillingState;
    if (billing.providerStatusIsLoading || billing.isLoading) {
      state = { kind: 'loading' };
    } else if (
      billing.providerStatusError ||
      billing.listError ||
      !billing.accounts ||
      !billing.assignments
    ) {
      state = { kind: 'error' };
    } else if (
      billing.providerState !== BillingProviderState.AVAILABLE &&
      billing.providerState !== BillingProviderState.UNAVAILABLE
    ) {
      state = { kind: 'error' };
    } else {
      state = tenantBillingState(tenant.id, billing, t);
    }

    steps.push({ type: 'billing-account', state });
  }

  steps.push({
    type: 'identity-provider',
    state: tenant.status?.state,
    tenantName: tenant.status?.idpTenantName,
  });

  return steps;
};
