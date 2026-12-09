import type { TFunction } from 'i18next';

import type { BillingAccount, Tenant, TenantBillingAssignment } from '@osac/types/private';

import { billingAccountDisplayName } from '../../../api/v1/billing-account';

export const EXTERNAL_BILLING_ID_MAX_LENGTH = 256;

export type TenantBillingChoice = 'link' | 'later';

export interface TenantValues {
  name: string;
  primaryDomain: string;
  additionalDomains: string[];
  externalBillingId: string;
  billingChoice: TenantBillingChoice;
  /** Form-only provider key for the link section. It is never sent to the API. */
  billingProvider: string;
  billingAccountId: string;
  billingAccountName: string;
}

export const getTenantValues = (
  tenant: Tenant | undefined,
  currentAssignment: TenantBillingAssignment | undefined,
  t: TFunction,
  providerKey = '',
  currentAccount?: BillingAccount,
): TenantValues => {
  const domains = tenant?.spec?.domains ?? [];
  const billingAccount = currentAssignment?.spec?.billingAccount;

  return {
    name: tenant?.metadata?.name ?? '',
    primaryDomain: domains[0] ?? '',
    additionalDomains: domains.slice(1),
    externalBillingId: tenant?.spec?.externalBillingId ?? '',
    billingChoice: 'link',
    billingProvider: providerKey,
    billingAccountId: billingAccount?.id ?? '',
    billingAccountName: currentAccount
      ? billingAccountDisplayName(currentAccount, t)
      : (billingAccount?.name ?? ''),
  };
};

/** Every domain field the wizard shows, in the order the API stores them. */
export const getTenantDomains = (values: TenantValues): string[] =>
  [values.primaryDomain, ...values.additionalDomains].filter((domain) => domain.length > 0);

/** The tenant name is read-only, so only the domains can change here. */
export const areDomainsModified = (values: TenantValues, initialValues: TenantValues): boolean =>
  values.primaryDomain !== initialValues.primaryDomain ||
  values.additionalDomains.join('\n') !== initialValues.additionalDomains.join('\n');

export const isBillingStepModified = (values: TenantValues, initialValues: TenantValues): boolean =>
  values.externalBillingId !== initialValues.externalBillingId ||
  values.billingChoice !== initialValues.billingChoice ||
  values.billingProvider !== initialValues.billingProvider ||
  values.billingAccountId !== initialValues.billingAccountId;
