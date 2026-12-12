import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { describe, expect, it } from 'vitest';

import {
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentReason,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import {
  BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
  assignmentUpdateObject,
  hasPendingRemediation,
  isCurrentAssignment,
} from './billingAssignment';

const assignedFrom = timestampFromDate(new Date('2026-10-01T00:00:00Z'));
const assignedTo = timestampFromDate(new Date('2026-10-15T00:00:00Z'));

const assignment = (
  id: string,
  tenant: string,
  accountId: string,
  overrides: {
    effectiveTo?: boolean;
    state?: TenantBillingAssignmentConnectionState;
    message?: string;
    reason?: TenantBillingAssignmentReason;
  } = {},
) =>
  create(TenantBillingAssignmentSchema, {
    id,
    metadata: { name: `billing-${tenant}`, tenant },
    spec: { billingAccount: { id: accountId } },
    status: {
      connectionState: overrides.state ?? TenantBillingAssignmentConnectionState.CONNECTED,
      effectiveFromTimestamp: assignedFrom,
      effectiveToTimestamp: overrides.effectiveTo ? assignedTo : undefined,
      message: overrides.message ?? '',
      reason: overrides.reason ?? TenantBillingAssignmentReason.UNSPECIFIED,
    },
  });

describe('assignmentUpdateObject', () => {
  it('sends only the identity and the account reference', () => {
    const current = create(TenantBillingAssignmentSchema, {
      id: 'assignment-1',
      metadata: { name: 'billing-tenant-a', tenant: 'tenant-a', project: 'project-1', version: 3 },
      spec: { billingAccount: { id: 'account-old' } },
      status: {
        connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
        effectiveFromTimestamp: assignedFrom,
        message: 'provider detail that must not be sent',
      },
    });

    expect(assignmentUpdateObject(current, 'account-new')).toEqual({
      id: 'assignment-1',
      spec: { billingAccount: { id: 'account-new' } },
    });
  });
});

describe('BILLING_ASSIGNMENT_CURRENT_LIST_FILTER', () => {
  it('asks the server for assignments without an effective-to timestamp', () => {
    expect(BILLING_ASSIGNMENT_CURRENT_LIST_FILTER).toBe('!has(this.status.effective_to_timestamp)');
  });
});

describe('isCurrentAssignment', () => {
  it('treats an assignment without an effective-to timestamp as current', () => {
    expect(isCurrentAssignment(assignment('a', 't', 'acc'))).toBe(true);
    expect(isCurrentAssignment(assignment('a', 't', 'acc', { effectiveTo: true }))).toBe(false);
  });
});

describe('hasPendingRemediation', () => {
  it('uses the typed remediation reason and ignores the message', () => {
    expect(
      hasPendingRemediation(
        assignment('a', 't', 'acc', {
          state: TenantBillingAssignmentConnectionState.PENDING,
          reason: TenantBillingAssignmentReason.MANUAL_PROVIDER_REMEDIATION,
        }),
      ),
    ).toBe(true);
    expect(
      hasPendingRemediation(
        assignment('a', 't', 'acc', { reason: TenantBillingAssignmentReason.UNSPECIFIED }),
      ),
    ).toBe(false);
    expect(
      hasPendingRemediation(
        assignment('a', 't', 'acc', {
          state: TenantBillingAssignmentConnectionState.PENDING,
          reason: TenantBillingAssignmentReason.UNSPECIFIED,
          message: 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED: x',
        }),
      ),
    ).toBe(false);
  });
});
