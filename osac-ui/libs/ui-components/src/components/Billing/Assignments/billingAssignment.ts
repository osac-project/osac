import type { MessageInitShape } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  type TenantBillingAssignmentSchema,
} from '@osac/types/private';

import type { CelFilter } from '../../../api/cel';
import type { SelectFieldOption } from '../../Form/SelectField';
import {
  billingAccountAvailabilityLabel,
  billingAccountDisplayName,
  isBillingAccountSelectable,
} from '../billingAccount';

export const PENDING_REMEDIATION_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';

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
      isAriaDisabled:
        account.id !== currentAccountId &&
        !isBillingAccountSelectable(account.status?.state, alreadyLinked),
    };
  });
};

// The reason has no enum; it is the message prefix.
// See proto/private/osac/private/v1/tenant_billing_assignment_type.proto:75.
export const hasPendingRemediation = (assignment: TenantBillingAssignment) =>
  assignment.status?.connectionState === TenantBillingAssignmentConnectionState.PENDING &&
  assignment.status.message?.startsWith(`${PENDING_REMEDIATION_REASON}:`) === true;

const assignmentNameForTenant = (tenantId: string) => {
  const tenantName =
    tenantId
      .toLowerCase()
      .replace(/[^a-z0-9-]/g, '-')
      .slice(0, 55)
      .replace(/-+$/g, '') || 'tenant';
  return `billing-${tenantName}`;
};

const assignmentCreateObject = (tenantId: string, accountId: string) => ({
  metadata: { name: assignmentNameForTenant(tenantId), tenant: tenantId },
  spec: { billingAccount: { id: accountId } },
});

export interface BillingListRefetchResult<Item> {
  isError: boolean;
  error: unknown;
  data?: { items?: Item[] };
}

export type BillingAssignmentAlert =
  | { variant: 'warning'; title: string; message: string }
  | { variant: 'danger'; error: unknown };

export const refetchBillingLists = async (
  refetchAccounts: () => Promise<BillingListRefetchResult<BillingAccount>>,
  refetchAssignments: () => Promise<BillingListRefetchResult<TenantBillingAssignment>>,
) => {
  const [accountsResult, assignmentsResult] = await Promise.all([
    refetchAccounts(),
    refetchAssignments(),
  ]);
  if (accountsResult.isError || assignmentsResult.isError) {
    return {
      ok: false as const,
      error: accountsResult.error ?? assignmentsResult.error,
    };
  }
  return {
    ok: true as const,
    accounts: accountsResult.data?.items ?? [],
    assignments: assignmentsResult.data?.items ?? [],
  };
};

type AssignmentCreate = (
  object: MessageInitShape<typeof TenantBillingAssignmentSchema>,
) => Promise<{ object?: TenantBillingAssignment }>;

export const createAssignmentAfterRevalidation = async (
  refetchAccounts: () => Promise<BillingListRefetchResult<BillingAccount>>,
  refetchAssignments: () => Promise<BillingListRefetchResult<TenantBillingAssignment>>,
  create: AssignmentCreate,
  tenantId: string,
  accountId: string,
  t: TFunction,
) => {
  const fresh = await refetchBillingLists(refetchAccounts, refetchAssignments);
  if (!fresh.ok) {
    return { ok: false as const, error: fresh.error };
  }
  const selectionMessage = assignmentSelectionMessage(
    fresh.accounts,
    fresh.assignments,
    tenantId,
    accountId,
    t,
  );
  if (selectionMessage) {
    return { ok: false as const, message: selectionMessage };
  }
  return { ok: true as const, response: await create(assignmentCreateObject(tenantId, accountId)) };
};

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  spec: { billingAccount: { id: accountId } },
});

export const assignmentChangedMessage = (t: TFunction) =>
  t(
    'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
  );

export const assignmentSelectionMessage = (
  freshAccounts: BillingAccount[],
  freshAssignments: TenantBillingAssignment[],
  tenantId: string,
  accountId: string,
  t: TFunction,
  currentAssignmentId?: string,
): string | undefined => {
  const currentAssignment = currentAssignmentId
    ? freshAssignments.find(
        (assignment) => assignment.id === currentAssignmentId && isCurrentAssignment(assignment),
      )
    : undefined;
  if (currentAssignmentId && !currentAssignment) {
    return assignmentChangedMessage(t);
  }

  const account = freshAccounts.find((candidate) => candidate.id === accountId);
  if (!account || account.status?.state !== BillingAccountState.ACTIVE) {
    return account?.status?.state === BillingAccountState.INACTIVE
      ? t(
          'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
        )
      : t(
          'The billing account state is not currently known. The lists have been refreshed; choose an active account.',
        );
  }

  if (currentAssignment?.spec?.billingAccount?.id === accountId) {
    return t(
      'This billing account is already linked to this tenant. The lists have been refreshed; choose a different account.',
    );
  }

  const linkedToAnotherTenant = freshAssignments.some(
    (assignment) =>
      isCurrentAssignment(assignment) &&
      assignment.id !== currentAssignmentId &&
      assignment.spec?.billingAccount?.id === accountId,
  );
  if (!isBillingAccountSelectable(account.status?.state, linkedToAnotherTenant)) {
    return t(
      'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
    );
  }

  const tenantAlreadyLinked = freshAssignments.some(
    (assignment) =>
      isCurrentAssignment(assignment) &&
      assignment.id !== currentAssignmentId &&
      assignment.metadata?.tenant === tenantId,
  );
  if (!currentAssignmentId && tenantAlreadyLinked) {
    return t(
      'This tenant already has a billing account. The list has been refreshed; review the current assignment and try again.',
    );
  }
  return undefined;
};
