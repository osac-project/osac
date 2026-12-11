import {
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
} from '@osac/types/private';

import type { CelFilter } from '../../../api/cel';

export const PENDING_REMEDIATION_REASON = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED';

// The service documents this filter for current assignments. Filtering after the
// request would drop current rows that fall outside the default 100-row page.
export const BILLING_ASSIGNMENT_CURRENT_LIST_FILTER =
  '!has(this.status.effective_to_timestamp)' as CelFilter<TenantBillingAssignment>;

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
