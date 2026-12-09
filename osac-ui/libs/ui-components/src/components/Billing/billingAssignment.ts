import type { MessageInitShape } from '@bufbuild/protobuf';
import type { TFunction } from 'i18next';

import {
  type BillingAccount,
  BillingAccountState,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  type TenantBillingAssignmentSchema,
} from '@osac/types/private';

import {
  billingAccountAvailabilityLabel,
  billingAccountDisplayName,
  isBillingAccountSelectable,
  validBillingAccounts,
} from '../../api/v1/billing-account';
import { type SafeBillingError, mapBillingConnectError } from '../../api/v1/billing-errors';
import type { SelectFieldOption } from '../Form/SelectField';

export const PENDING_REMEDIATION_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';

export const isCurrentAssignment = (assignment: TenantBillingAssignment) =>
  !assignment.status?.effectiveToTimestamp;

export const currentLinkedAccountIds = (assignments: TenantBillingAssignment[]) =>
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
  const accountNames = accounts.map((account) => billingAccountDisplayName(account, t));
  const accountNameCounts = accountNames.reduce((counts, accountName) => {
    if (accountName) {
      counts.set(accountName, (counts.get(accountName) ?? 0) + 1);
    }
    return counts;
  }, new Map<string, number>());
  return accounts.map((account, index) => {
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

export const hasPendingRemediation = (assignment: TenantBillingAssignment) =>
  assignment.status?.connectionState === TenantBillingAssignmentConnectionState.PENDING &&
  assignment.status.message?.startsWith(`${PENDING_REMEDIATION_REASON}:`) === true;

export const assignmentNameForTenant = (tenantId: string) => {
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

interface BillingListRefetchResult<Item> {
  isError: boolean;
  error: unknown;
  data?: { items?: Item[] };
}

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
      error: mapBillingConnectError(accountsResult.error ?? assignmentsResult.error),
    };
  }
  return {
    ok: true as const,
    accounts: validBillingAccounts(accountsResult.data?.items ?? []),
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
) => {
  const fresh = await refetchBillingLists(refetchAccounts, refetchAssignments);
  if (!fresh.ok) {
    return { ok: false as const, error: fresh.error };
  }
  const selectionError = assignmentSelectionError(
    fresh.accounts,
    fresh.assignments,
    tenantId,
    accountId,
  );
  if (selectionError) {
    return { ok: false as const, error: selectionError };
  }
  return { ok: true as const, response: await create(assignmentCreateObject(tenantId, accountId)) };
};

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  metadata: {
    name: assignment.metadata?.name,
    tenant: assignment.metadata?.tenant,
    project: assignment.metadata?.project,
    version: assignment.metadata?.version,
  },
  spec: { billingAccount: { id: accountId } },
  status: { effectiveFromTimestamp: assignment.status?.effectiveFromTimestamp },
});

export const assignmentSelectionError = (
  freshAccounts: BillingAccount[],
  freshAssignments: TenantBillingAssignment[],
  tenantId: string,
  accountId: string,
  currentAssignmentId?: string,
): SafeBillingError | undefined => {
  const currentAssignment = currentAssignmentId
    ? freshAssignments.find(
        (assignment) => assignment.id === currentAssignmentId && isCurrentAssignment(assignment),
      )
    : undefined;
  if (currentAssignmentId && !currentAssignment) {
    return { kind: 'conflict', reasonCode: 'BILLING_OPERATION_RETRY' };
  }

  const account = freshAccounts.find((candidate) => candidate.id === accountId);
  if (!account || account.status?.state !== BillingAccountState.ACTIVE) {
    return {
      kind: 'conflict',
      reasonCode:
        account?.status?.state === BillingAccountState.INACTIVE
          ? 'ACCOUNT_INACTIVE'
          : 'ACCOUNT_STATE_UNKNOWN',
    };
  }

  if (currentAssignment?.spec?.billingAccount?.id === accountId) {
    return { kind: 'conflict', reasonCode: 'ACCOUNT_ALREADY_BOUND' };
  }

  const linkedToAnotherTenant = freshAssignments.some(
    (assignment) =>
      isCurrentAssignment(assignment) &&
      assignment.id !== currentAssignmentId &&
      assignment.spec?.billingAccount?.id === accountId,
  );
  if (!isBillingAccountSelectable(account.status?.state, linkedToAnotherTenant)) {
    return { kind: 'conflict', reasonCode: 'ACCOUNT_ALREADY_BOUND' };
  }

  const tenantAlreadyLinked = freshAssignments.some(
    (assignment) =>
      isCurrentAssignment(assignment) &&
      assignment.id !== currentAssignmentId &&
      assignment.metadata?.tenant === tenantId,
  );
  if (!currentAssignmentId && tenantAlreadyLinked) {
    return { kind: 'conflict', reasonCode: 'TENANT_ALREADY_BOUND' };
  }
  return undefined;
};
