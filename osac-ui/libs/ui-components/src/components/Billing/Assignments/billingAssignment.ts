import { type TenantBillingAssignment, TenantBillingAssignmentReason } from '@osac/types/private';

import type { CelFilter } from '../../../api/cel';

// The service documents this filter for current assignments. Filtering after the
// request would drop current rows that fall outside the default 100-row page.
export const BILLING_ASSIGNMENT_CURRENT_LIST_FILTER =
  '!has(this.status.effective_to_timestamp)' as CelFilter<TenantBillingAssignment>;

export const isCurrentAssignment = (assignment: TenantBillingAssignment) =>
  !assignment.status?.effectiveToTimestamp;

export const hasPendingRemediation = (assignment: TenantBillingAssignment): boolean =>
  assignment.status?.reason === TenantBillingAssignmentReason.MANUAL_PROVIDER_REMEDIATION;

export type BillingAssignmentAlert =
  | { variant: 'warning'; title: string; message: string }
  | { variant: 'danger'; error: unknown };

export const assignmentUpdateObject = (assignment: TenantBillingAssignment, accountId: string) => ({
  id: assignment.id,
  spec: { billingAccount: { id: accountId } },
});
