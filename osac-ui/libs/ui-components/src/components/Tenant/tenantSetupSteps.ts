import type { TFunction } from 'i18next';

import { BillingProviderState, type Tenant, TenantState } from '@osac/types/private';

import { tenantBillingState } from './tenantBilling';
import type { TenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';

export type TenantSetupBilling = Pick<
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

type TenantSetupStep =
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

export type TenantSetupStatus =
  | 'ready'
  | 'needs-billing'
  | 'needs-identity-provider'
  | 'loading'
  | 'unavailable';

export const getTenantSetupSteps = (
  tenant: Tenant,
  billing: TenantSetupBilling,
  t?: TFunction,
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

export const getTenantSetupStatus = (
  steps: TenantSetupStep[],
  billing: TenantSetupBilling,
): TenantSetupStatus => {
  const identityProvider = steps.find((step) => step.type === 'identity-provider');
  if (identityProvider?.state !== TenantState.SYNCED) {
    return 'needs-identity-provider';
  }

  if (billing.providerStatusIsLoading || billing.isLoading) {
    return 'loading';
  }

  if (
    billing.providerStatusError ||
    (billing.providerState !== BillingProviderState.AVAILABLE &&
      billing.providerState !== BillingProviderState.UNAVAILABLE &&
      billing.providerState !== BillingProviderState.NOT_CONFIGURED)
  ) {
    return 'unavailable';
  }

  const billingAccount = steps.find((step) => step.type === 'billing-account');
  if (!billingAccount) {
    return 'ready';
  }

  if (billingAccount.state.kind === 'loading') {
    return 'loading';
  }

  if (billingAccount.state.kind === 'error') {
    return 'unavailable';
  }

  return billingAccount.state.kind === 'connected' ? 'ready' : 'needs-billing';
};
