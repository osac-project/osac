import type { TenantBillingAssignment } from '@osac/types/private';

import { isCurrentAssignment } from '../Billing/Assignments/billingAssignment';

export const currentTenantAssignment = (
  tenantId: string,
  assignments: TenantBillingAssignment[] = [],
): TenantBillingAssignment | undefined =>
  assignments.find(
    (assignment) => assignment.metadata?.tenant === tenantId && isCurrentAssignment(assignment),
  );
