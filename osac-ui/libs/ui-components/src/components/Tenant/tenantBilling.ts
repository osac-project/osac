import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import type { TenantBilling } from './useTenantBilling';
import {
  billingAccountDisplayName,
  tenantBillingAssignmentStateLabel,
} from './billing-account';
import { isCurrentAssignment } from '../Billing/Assignments/billingAssignment';

interface TenantBillingData {
  accounts?: BillingAccount[];
  assignments?: TenantBillingAssignment[];
}

export type TenantBillingState =
  | { kind: 'not-linked' }
  | { kind: 'pending' }
  | { kind: 'failed' }
  | { kind: 'account-inactive'; accountName?: string }
  | { kind: 'account-unknown'; accountName?: string }
  | { kind: 'connected'; accountName: string };

export const currentTenantAssignment = (
  tenantId: string,
  assignments: TenantBillingAssignment[] = [],
): TenantBillingAssignment | undefined =>
  assignments.find(
    (assignment) => assignment.metadata?.tenant === tenantId && isCurrentAssignment(assignment),
  );

/** A tenant without a current assignment keeps its free-text ID, even when billing is configured. */
export const showsFreeTextBillingId = (
  tenantId: string,
  billing: Pick<TenantBilling, 'configured' | 'isLoading' | 'listError' | 'assignments'>,
): boolean =>
  !billing.configured ||
  (!billing.isLoading &&
    !billing.listError &&
    !currentTenantAssignment(tenantId, billing.assignments));

export const tenantBillingState = (
  tenantId: string,
  { accounts = [], assignments = [] }: TenantBillingData,
  t?: TFunction,
): TenantBillingState => {
  const assignment = currentTenantAssignment(tenantId, assignments);
  if (!assignment) {
    return { kind: 'not-linked' };
  }
  const connectionState = assignment.status?.connectionState;
  if (connectionState === TenantBillingAssignmentConnectionState.PENDING) {
    return { kind: 'pending' };
  }
  if (connectionState === TenantBillingAssignmentConnectionState.FAILED) {
    return { kind: 'failed' };
  }
  if (connectionState !== TenantBillingAssignmentConnectionState.CONNECTED) {
    return { kind: 'pending' };
  }
  const account = accounts.find(
    (candidate) => candidate.id === assignment.spec?.billingAccount?.id,
  );
  const accountName = account && t ? billingAccountDisplayName(account, t) : '';
  switch (account?.status?.state) {
    case BillingAccountState.ACTIVE:
      return { kind: 'connected', accountName };
    case BillingAccountState.INACTIVE:
      return { kind: 'account-inactive', accountName: accountName || undefined };
    default:
      return { kind: 'account-unknown', accountName: accountName || undefined };
  }
};

export const tenantBillingStateLabel = (
  state: TenantBillingState,
  providerName: string,
  t: TFunction,
): string => {
  switch (state.kind) {
    case 'pending':
      return tenantBillingAssignmentStateLabel(TenantBillingAssignmentConnectionState.PENDING, t);
    case 'failed':
      return tenantBillingAssignmentStateLabel(TenantBillingAssignmentConnectionState.FAILED, t);
    case 'account-inactive':
      return t('Billing account inactive');
    case 'account-unknown':
      return t('Billing account state unknown');
    case 'connected':
      return t('Linked {{provider}} billing account: {{name}}', {
        provider: providerName,
        name: state.accountName,
      });
    case 'not-linked':
      return t('Billing not linked yet');
  }
};

/** Shows the setup link in the tile footer and list status cell for billing still being set up or inactive. */
export const showsTenantBillingSetupLink = (
  tenantId: string,
  billing: Pick<
    TenantBilling,
    'configured' | 'isLoading' | 'listError' | 'accounts' | 'assignments'
  >,
): boolean => {
  if (!billing.configured || billing.isLoading || billing.listError) {
    return false;
  }
  const { kind } = tenantBillingState(tenantId, billing);
  return kind === 'pending' || kind === 'account-inactive';
};

export const tenantBillingFieldLabel = (configured: boolean, t: TFunction): string =>
  configured ? t('Billing account') : t('External billing ID');
