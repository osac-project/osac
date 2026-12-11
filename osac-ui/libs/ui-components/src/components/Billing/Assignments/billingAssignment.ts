import {
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

export const PENDING_REMEDIATION_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';

export const isCurrentAssignment = (assignment: TenantBillingAssignment) =>
  !assignment.status?.effectiveToTimestamp;

// The reason has no enum; it is the message prefix.
// See proto/private/osac/private/v1/tenant_billing_assignment_type.proto:75.
export const hasPendingRemediation = (assignment: TenantBillingAssignment) =>
  assignment.status?.connectionState === TenantBillingAssignmentConnectionState.PENDING &&
  assignment.status.message?.startsWith(`${PENDING_REMEDIATION_REASON}:`) === true;

export type BillingAssignmentAlert =
  | { variant: 'warning'; title: string; message: string }
  | { variant: 'danger'; error: unknown };

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  spec: { billingAccount: { id: accountId } },
});
