import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { describe, expect, it } from 'vitest';

import {
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import { currentTenantAssignment } from './tenantBilling';

const endedAt = timestampFromDate(new Date('2026-10-15T00:00:00Z'));

const assignment = (
  id: string,
  tenant: string,
  accountId: string,
  connectionState: TenantBillingAssignmentConnectionState,
  ended = false,
) =>
  create(TenantBillingAssignmentSchema, {
    id,
    metadata: { name: `billing-${tenant}`, tenant },
    spec: { billingAccount: { id: accountId } },
    status: {
      connectionState,
      ...(ended ? { effectiveToTimestamp: endedAt } : {}),
    },
  });

describe('currentTenantAssignment', () => {
  it('picks the open assignment for the tenant and ignores ended intervals', () => {
    const assignments = [
      assignment(
        'old',
        'tenant-a',
        'acct-1',
        TenantBillingAssignmentConnectionState.CONNECTED,
        true,
      ),
      assignment('current', 'tenant-a', 'acct-2', TenantBillingAssignmentConnectionState.CONNECTED),
      assignment('other', 'tenant-b', 'acct-3', TenantBillingAssignmentConnectionState.PENDING),
    ];

    expect(currentTenantAssignment('tenant-a', assignments)?.id).toBe('current');
    expect(currentTenantAssignment('tenant-c', assignments)).toBeUndefined();
  });

  it('matches on metadata.tenant only', () => {
    const untagged = create(TenantBillingAssignmentSchema, {
      id: 'untagged',
      spec: { billingAccount: { id: 'acct-1' } },
    });

    expect(currentTenantAssignment('tenant-a', [untagged])).toBeUndefined();
  });
});
