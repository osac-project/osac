import {
  type TenantBillingAssignment,
  TenantBillingAssignmentReason,
} from '@osac/types/private';

import type { CelFilter } from '../../../api/cel';

// The service documents this filter for current assignments. Filtering after the
// request would drop current rows that fall outside the default 100-row page.
export const BILLING_ASSIGNMENT_CURRENT_LIST_FILTER =
  '!has(this.status.effective_to_timestamp)' as CelFilter<TenantBillingAssignment>;

export const isCurrentAssignment = (assignment: TenantBillingAssignment) =>
  !assignment.status?.effectiveToTimestamp;

const currentLinkedAccountIds = (assignments: TenantBillingAssignment[]) =>
  new Set(
    assignments
      .filter(isCurrentAssignment)
      .map((assignment) => assignment.spec?.billingAccount?.id ?? ''),
  );

export const billingAccountSelectOptions = (
  accounts: BillingAccount[],
  assignments: TenantBillingAssignment[],
  t: TFunction,
  ignoredAssignmentId?: string,
): SelectFieldOption[] => {
  const linkedAccountIds = currentLinkedAccountIds(
    ignoredAssignmentId
      ? assignments.filter((assignment) => assignment.id !== ignoredAssignmentId)
      : assignments,
  );
  const currentAccountId = ignoredAssignmentId
    ? assignments.find((assignment) => assignment.id === ignoredAssignmentId)?.spec?.billingAccount
        ?.id
    : undefined;
  const activeAccounts = accounts.filter(
    (account) =>
      account.status?.state === BillingAccountState.ACTIVE &&
      (account.status.displayName ?? '').trim() !== '',
  );
  const accountNames = activeAccounts.map((account) => billingAccountDisplayName(account, t));
  const accountNameCounts = accountNames.reduce((counts, accountName) => {
    if (accountName) {
      counts.set(accountName, (counts.get(accountName) ?? 0) + 1);
    }
    return counts;
  }, new Map<string, number>());
  return activeAccounts.map((account, index) => {
    const alreadyLinked = linkedAccountIds.has(account.id);
    const availability = billingAccountAvailabilityLabel(account.status?.state, alreadyLinked, t);
    const accountName = accountNames[index];
    const label =
      (accountNameCounts.get(accountName) ?? 0) > 1
        ? `${accountName} (${account.id})`
        : accountName;
    return {
      value: account.id,
      label: availability ? `${label} — ${availability}` : label,
      description: availability,
      isDisabled:
        account.id !== currentAccountId &&
        !isBillingAccountSelectable(account.status?.state, alreadyLinked),
    };
  });
};

export const hasPendingRemediation = (assignment: TenantBillingAssignment): boolean =>
  assignment.status?.reason === TenantBillingAssignmentReason.MANUAL_PROVIDER_REMEDIATION;

export type BillingAssignmentAlert =
  | { variant: 'warning'; title: string; message: string }
  | { variant: 'danger'; error: unknown };

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  spec: { billingAccount: { id: accountId } },
});
