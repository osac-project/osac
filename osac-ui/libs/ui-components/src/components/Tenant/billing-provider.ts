import { BillingProviderState } from '@osac/types/private';

export const billingProviderDisplayName = (providerKey: string): string =>
  providerKey === 'm360' ? 'M360' : providerKey;

export const isBillingProviderConfigured = (state: BillingProviderState | undefined): boolean =>
  state === BillingProviderState.AVAILABLE || state === BillingProviderState.UNAVAILABLE;
