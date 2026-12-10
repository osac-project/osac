import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import { cel } from '../../api/cel';

export const BILLING_ACCOUNT_LIST_FILTER = cel<BillingAccount>((filter) =>
  filter.or(
    filter.field('status.displayName').notEquals(''),
    filter.field('status.state').equals(BillingAccountState.ACTIVE),
  ),
);

export const billingAccountDisplayName = (account: BillingAccount, t: TFunction): string =>
  (account.status?.displayName ?? '').trim() !== ''
    ? (account.status?.displayName ?? '')
    : account.status?.state === BillingAccountState.ACTIVE
      ? t('Unnamed billing account ({{id}})', { id: account.id })
      : '';

export const isBillingAccountSelectable = (
  state: BillingAccountState | undefined,
  alreadyLinked: boolean,
): boolean => state === BillingAccountState.ACTIVE && !alreadyLinked;

export const billingAccountStateLabel = (
  state: BillingAccountState | undefined,
  t: TFunction,
): string => {
  switch (state) {
    case BillingAccountState.ACTIVE:
      return t('Active');
    case BillingAccountState.INACTIVE:
      return t('Inactive');
    default:
      return t('Unknown');
  }
};

export const billingAccountAvailabilityLabel = (
  state: BillingAccountState | undefined,
  alreadyLinked: boolean,
  t: TFunction,
): string | undefined => {
  if (state === BillingAccountState.INACTIVE) {
    return t('Billing account inactive');
  }
  if (state !== BillingAccountState.ACTIVE) {
    return t('Billing account state unknown');
  }
  if (alreadyLinked) {
    return t('Already linked');
  }
  return undefined;
};

export const tenantBillingAssignmentStateLabel = (
  state: TenantBillingAssignmentConnectionState | undefined,
  t: TFunction,
): string => {
  switch (state) {
    case TenantBillingAssignmentConnectionState.PENDING:
      return t('Billing pending');
    case TenantBillingAssignmentConnectionState.CONNECTED:
      return t('Billing connected');
    case TenantBillingAssignmentConnectionState.FAILED:
      return t('Billing account not linked');
    default:
      return t('Billing not linked yet');
  }
};
