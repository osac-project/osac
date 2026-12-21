import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import {
  currentTenantAssignment,
  tenantBillingFieldLabel,
  tenantBillingState,
  tenantBillingStateLabel,
  tenantBillingStatusKind,
} from './tenantBilling';

const t = ((key: string, options?: Record<string, string>) =>
  options
    ? Object.entries(options).reduce(
        (text, [name, value]) => text.replace(`{{${name}}}`, value),
        key,
      )
    : key) as TFunction;

const endedAt = timestampFromDate(new Date('2026-10-15T00:00:00Z'));

const account = (id: string, state: BillingAccountState, displayName = 'Production account') =>
  create(BillingAccountSchema, { id, status: { displayName, state } });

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

describe('tenantBillingState', () => {
  const accounts = [
    account('acct-active', BillingAccountState.ACTIVE),
    account('acct-inactive', BillingAccountState.INACTIVE, 'Legacy account'),
    account('acct-unknown', BillingAccountState.UNKNOWN, 'Unclassified account'),
  ];

  it('reports not linked when the tenant has no open assignment', () => {
    expect(tenantBillingState('tenant-a', { accounts, assignments: [] }, t)).toEqual({
      kind: 'not-linked',
    });
  });

  it('reports pending before looking at the account', () => {
    const assignments = [
      assignment('a1', 'tenant-a', 'acct-inactive', TenantBillingAssignmentConnectionState.PENDING),
    ];

    expect(tenantBillingState('tenant-a', { accounts, assignments }, t)).toEqual({
      kind: 'pending',
    });
  });

  it('reports failed assignments as not linked', () => {
    const assignments = [
      assignment('a1', 'tenant-a', 'acct-active', TenantBillingAssignmentConnectionState.FAILED),
    ];

    expect(tenantBillingState('tenant-a', { accounts, assignments }, t)).toEqual({
      kind: 'failed',
    });
  });

  it('reports a connected active account with its display name', () => {
    const assignments = [
      assignment('a1', 'tenant-a', 'acct-active', TenantBillingAssignmentConnectionState.CONNECTED),
    ];

    expect(tenantBillingState('tenant-a', { accounts, assignments }, t)).toEqual({
      kind: 'connected',
      accountName: 'Production account',
    });
  });

  it('uses the full account ID for a connected active account without a label', () => {
    const unnamed = account('account-with-full-id', BillingAccountState.ACTIVE, ' ');
    const assignments = [
      assignment('a1', 'tenant-a', unnamed.id, TenantBillingAssignmentConnectionState.CONNECTED),
    ];

    expect(tenantBillingState('tenant-a', { accounts: [unnamed], assignments }, t)).toEqual({
      kind: 'connected',
      accountName: 'Unnamed billing account (account-with-full-id)',
    });
  });

  it('reports inactive and unknown accounts with available display names', () => {
    const inactive = [
      assignment(
        'a1',
        'tenant-a',
        'acct-inactive',
        TenantBillingAssignmentConnectionState.CONNECTED,
      ),
    ];
    const unknown = [
      assignment(
        'a2',
        'tenant-b',
        'acct-unknown',
        TenantBillingAssignmentConnectionState.CONNECTED,
      ),
    ];
    const missing = [
      assignment('a3', 'tenant-c', 'acct-gone', TenantBillingAssignmentConnectionState.CONNECTED),
    ];

    expect(tenantBillingState('tenant-a', { accounts, assignments: inactive }, t)).toEqual({
      kind: 'account-inactive',
      accountName: 'Legacy account',
    });
    expect(tenantBillingState('tenant-b', { accounts, assignments: unknown }, t)).toEqual({
      kind: 'account-details-unavailable',
      accountName: 'Unclassified account',
    });
    expect(tenantBillingState('tenant-c', { accounts, assignments: missing }, t)).toEqual({
      kind: 'account-details-unavailable',
    });
  });
});

describe('tenantBillingStateLabel', () => {
  it('uses text labels for every state', () => {
    expect(tenantBillingStateLabel({ kind: 'not-linked' }, 'M360', t)).toBe(
      'Billing not linked yet',
    );
    expect(tenantBillingStateLabel({ kind: 'pending' }, 'M360', t)).toBe('Billing pending');
    expect(tenantBillingStateLabel({ kind: 'failed' }, 'M360', t)).toBe(
      'Billing account not linked',
    );
    expect(tenantBillingStateLabel({ kind: 'account-inactive' }, 'M360', t)).toBe(
      'Billing account inactive',
    );
    expect(tenantBillingStateLabel({ kind: 'account-details-unavailable' }, 'M360', t)).toBe(
      'Details unavailable',
    );
    expect(
      tenantBillingStateLabel({ kind: 'connected', accountName: 'Production account' }, 'M360', t),
    ).toBe('Linked M360 billing account: Production account');
  });
});

describe('tenantBillingStatusKind', () => {
  it.each([
    ['connected', 'ready'],
    ['pending', 'progressing'],
    ['failed', 'failed'],
    ['account-inactive', 'failed'],
    ['account-details-unavailable', 'unspecified'],
    ['not-linked', 'unspecified'],
  ] as const)('maps %s to the resource status %s', (state, expected) => {
    expect(tenantBillingStatusKind(state)).toBe(expected);
  });
});

describe('tenantBillingFieldLabel', () => {
  it('labels the column as billing only when billing is configured', () => {
    expect(tenantBillingFieldLabel(true, t)).toBe('Billing account');
    expect(tenantBillingFieldLabel(false, t)).toBe('External billing ID');
  });
});
