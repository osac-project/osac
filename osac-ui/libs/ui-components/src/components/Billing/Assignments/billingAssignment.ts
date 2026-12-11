import {
  type BillingAccount,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

const PENDING_REMEDIATION_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';

export const isCurrentAssignment = (assignment: TenantBillingAssignment) =>
  !assignment.status?.effectiveToTimestamp;

// The reason has no enum; it is the message prefix.
// See proto/private/osac/private/v1/tenant_billing_assignment_type.proto:75.
export const hasPendingRemediation = (assignment: TenantBillingAssignment) =>
  assignment.status?.connectionState === TenantBillingAssignmentConnectionState.PENDING &&
  assignment.status.message?.startsWith(`${PENDING_REMEDIATION_REASON}:`) === true;

interface BillingListRefetchResult<Item> {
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

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  spec: { billingAccount: { id: accountId } },
});
