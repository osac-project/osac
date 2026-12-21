import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import type { TenantBilling } from './useTenantBilling';
import { isCurrentAssignment } from '../Billing/Assignments/billingAssignment';
import {
  billingAccountDisplayName,
  tenantBillingAssignmentStateLabel,
} from '../Billing/billingAccount';
import type { StatusKind } from '../Resource/ResourceStatusLabel';

interface TenantBillingData {
  accounts?: BillingAccount[];
  assignments?: TenantBillingAssignment[];
}

export type TenantBillingState =
  | { kind: 'not-linked' }
  | { kind: 'pending' }
  | { kind: 'failed' }
  | { kind: 'account-inactive'; accountName?: string }
  | { kind: 'account-details-unavailable'; accountName?: string }
  | { kind: 'connected'; accountName: string };

export const tenantBillingStatusKind = (state: TenantBillingState['kind']): StatusKind => {
  switch (state) {
    case 'connected':
      return 'ready';
    case 'pending':
      return 'progressing';
    case 'failed':
    case 'account-inactive':
      return 'failed';
    case 'not-linked':
    case 'account-details-unavailable':
      return 'unspecified';
  }
};

export const currentTenantAssignment = (
  tenantId: string,
  assignments: TenantBillingAssignment[] = [],
): TenantBillingAssignment | undefined =>
  assignments.find(
    (assignment) => assignment.metadata?.tenant === tenantId && isCurrentAssignment(assignment),
  );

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
  t: TFunction,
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
  const accountName = account ? billingAccountDisplayName(account, t) : '';
  switch (account?.status?.state) {
    case BillingAccountState.ACTIVE:
      return { kind: 'connected', accountName };
    case BillingAccountState.INACTIVE:
      return { kind: 'account-inactive', accountName: accountName || undefined };
    default:
      return { kind: 'account-details-unavailable', accountName: accountName || undefined };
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
    case 'account-details-unavailable':
      return t('Details unavailable');
    case 'connected':
      return t('Linked {{provider}} billing account: {{name}}', {
        provider: providerName,
        name: state.accountName,
      });
    case 'not-linked':
      return t('Billing not linked yet');
  }
};

export const showsTenantBillingSetupLink = (
  tenantId: string,
  billing: Pick<
    TenantBilling,
    'configured' | 'isLoading' | 'listError' | 'accounts' | 'assignments'
  >,
  t: TFunction,
): boolean => {
  if (!billing.configured || billing.isLoading || billing.listError) {
    return false;
  }
  const { kind } = tenantBillingState(tenantId, billing, t);
  return kind === 'pending' || kind === 'account-inactive';
};

export const tenantBillingFieldLabel = (configured: boolean, t: TFunction): string =>
  configured ? t('Billing account') : t('External billing ID');
