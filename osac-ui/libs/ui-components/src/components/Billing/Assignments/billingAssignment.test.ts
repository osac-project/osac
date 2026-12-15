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
  BILLING_ASSIGNMENT_CURRENT_LIST_FILTER,
  assignmentChangedMessage,
  assignmentSelectionMessage,
  assignmentUpdateObject,
  billingAccountSelectOptions,
  createAssignmentAfterRevalidation,
  hasPendingRemediation,
  isCurrentAssignment,
} from './billingAssignment';

const t = ((key: string, options?: Record<string, string>) =>
  options
    ? Object.entries(options).reduce(
        (text, [name, value]) => text.replace(`{{${name}}}`, value),
        key,
      )
    : key) as TFunction;

const RFC1123_LABEL = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;

const assignedFrom = timestampFromDate(new Date('2026-10-01T00:00:00Z'));
const assignedTo = timestampFromDate(new Date('2026-10-15T00:00:00Z'));

const account = (id: string, state = BillingAccountState.ACTIVE) =>
  create(BillingAccountSchema, {
    id,
    status: { displayName: id, state },
  });

const assignment = (
  id: string,
  tenant: string,
  accountId: string,
  overrides: {
    effectiveTo?: boolean;
    state?: TenantBillingAssignmentConnectionState;
    message?: string;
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
    },
  });

describe('assignmentNameForTenant', () => {
  const generatedNameFor = async (tenantId: string) => {
    const createdNames: string[] = [];
    const result = await createAssignmentAfterRevalidation(
      () =>
        Promise.resolve({
          isError: false,
          error: undefined,
          data: { items: [account('account-a')] },
        }),
      () => Promise.resolve({ isError: false, error: undefined, data: { items: [] } }),
      (object) => {
        const createdAssignment = create(TenantBillingAssignmentSchema, object);
        createdNames.push(createdAssignment.metadata?.name ?? '');
        return Promise.resolve({ object: createdAssignment });
      },
      tenantId,
      'account-a',
      t,
    );
    expect(result.ok).toBe(true);
    expect(createdNames).toHaveLength(1);
    return createdNames[0];
  };

  it('builds a lowercase RFC 1123 label from the tenant ID', async () => {
    expect(await generatedNameFor('Tenant_ABC.def')).toBe('billing-tenant-abc-def');
  });

  it('keeps the whole generated name within 63 characters', async () => {
    const name = await generatedNameFor('a'.repeat(120));
    expect(name).toHaveLength(63);
    expect(name).toMatch(RFC1123_LABEL);
  });

  it('does not leave a trailing hyphen where the cap cuts a separator', async () => {
    const name = await generatedNameFor(`${'a'.repeat(54)}-x`);
    expect(name).toBe(`billing-${'a'.repeat(54)}`);
    expect(name).toMatch(RFC1123_LABEL);
  });

  it('falls back to a valid label when the tenant ID has no usable characters', async () => {
    expect(await generatedNameFor('---')).toBe('billing-tenant');
    expect(await generatedNameFor('')).toBe('billing-tenant');
  });
});

describe('billingAccountSelectOptions', () => {
  it('shows only active accounts and marks linked accounts as aria-disabled', () => {
    const accounts = [
      account('account-a'),
      account('account-b'),
      account('account-c', BillingAccountState.INACTIVE),
      account('account-d', BillingAccountState.UNKNOWN),
    ];

    expect(
      billingAccountSelectOptions(accounts, [assignment('x', 'tenant-b', 'account-b')], t),
    ).toEqual([
      {
        value: 'account-a',
        label: 'account-a',
        description: undefined,
        isAriaDisabled: false,
      },
      {
        value: 'account-b',
        label: 'account-b — Already linked',
        description: 'Already linked',
        isAriaDisabled: true,
      },
    ]);
  });

  it('keeps the edited assignment current account selectable', () => {
    const options = billingAccountSelectOptions(
      [account('account-a'), account('account-b')],
      [assignment('x', 'tenant-a', 'account-a'), assignment('y', 'tenant-b', 'account-a')],
      t,
      'x',
    );

    expect(options.map(({ value, isAriaDisabled }) => [value, isAriaDisabled])).toEqual([
      ['account-a', false],
      ['account-b', false],
    ]);
  });

  it('omits a tenant current account when its state is inactive', () => {
    const accounts = [account('account-a'), account('account-c', BillingAccountState.INACTIVE)];
    const options = billingAccountSelectOptions(
      accounts,
      [assignment('x', 'tenant-a', 'account-c')],
      t,
      'x',
    );

    expect(options.map(({ value, isAriaDisabled }) => [value, isAriaDisabled])).toEqual([
      ['account-a', false],
    ]);
  });

  it('labels options with the display name and never with the external ID', () => {
    const named = create(BillingAccountSchema, {
      id: 'account-e',
      status: {
        displayName: 'Named account',
        state: BillingAccountState.ACTIVE,
        externalBillingAccountId: 'external-id-not-for-labels',
      },
    });

    const [option] = billingAccountSelectOptions([named], [], t);
    expect(option.label).toBe('Named account');
    expect(option.label).not.toContain('external-id-not-for-labels');
  });

  it('omits active accounts without a display name', () => {
    const unnamed = create(BillingAccountSchema, {
      id: 'billing-account-full-id',
      status: { state: BillingAccountState.ACTIVE },
    });
    const whitespaceOnly = create(BillingAccountSchema, {
      id: 'billing-account-whitespace-name',
      status: { displayName: '  \t ', state: BillingAccountState.ACTIVE },
    });

    expect(
      billingAccountSelectOptions([unnamed, whitespaceOnly, account('named-account')], [], t).map(
        ({ value }) => value,
      ),
    ).toEqual(['named-account']);
  });

  it('appends full IDs to duplicate labels', () => {
    const duplicate = (id: string) =>
      create(BillingAccountSchema, {
        id,
        status: { displayName: 'Shared account', state: BillingAccountState.ACTIVE },
      });

    expect(
      billingAccountSelectOptions(
        [duplicate('account-a-full'), duplicate('account-b-full')],
        [],
        t,
      ).map(({ label }) => label),
    ).toEqual(['Shared account (account-a-full)', 'Shared account (account-b-full)']);
  });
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
  it('requires a PENDING assignment whose message starts with the stable reason prefix', () => {
    const pending = TenantBillingAssignmentConnectionState.PENDING;
    const prefix = 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED:';
    expect(
      hasPendingRemediation(
        assignment('a', 't', 'acc', { state: pending, message: `${prefix} x` }),
      ),
    ).toBe(true);
    expect(
      hasPendingRemediation(assignment('a', 't', 'acc', { state: pending, message: 'other' })),
    ).toBe(false);
    expect(
      hasPendingRemediation(
        assignment('a', 't', 'acc', {
          state: TenantBillingAssignmentConnectionState.CONNECTED,
          message: `${prefix} x`,
        }),
      ),
    ).toBe(false);
  });
});

describe('assignmentChangedMessage', () => {
  it('reports a vanished assignment with the one shared message', () => {
    expect(assignmentChangedMessage(t)).toBe(
      'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
    );
  });
});

describe('assignmentSelectionMessage', () => {
  const freshAccounts = [
    account('account-a'),
    account('account-b'),
    account('account-c', BillingAccountState.INACTIVE),
  ];

  it('accepts an active, unlinked account for an untethered tenant', () => {
    expect(
      assignmentSelectionMessage(
        freshAccounts,
        [assignment('x', 'tenant-b', 'account-b')],
        'tenant-a',
        'account-a',
        t,
      ),
    ).toBeUndefined();
  });

  it('reports inactive and unknown account states as conflicts', () => {
    expect(assignmentSelectionMessage(freshAccounts, [], 'tenant-a', 'account-c', t)).toBe(
      'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
    );
    expect(
      assignmentSelectionMessage(
        [account('account-d', BillingAccountState.UNKNOWN)],
        [],
        'tenant-a',
        'account-d',
        t,
      ),
    ).toBe(
      'The billing account state is not currently known. The lists have been refreshed; choose an active account.',
    );
    expect(assignmentSelectionMessage(freshAccounts, [], 'tenant-a', 'missing', t)).toBe(
      'The billing account state is not currently known. The lists have been refreshed; choose an active account.',
    );
  });

  it('reports an account linked to another tenant as already bound', () => {
    expect(
      assignmentSelectionMessage(
        freshAccounts,
        [assignment('x', 'tenant-b', 'account-a')],
        'tenant-a',
        'account-a',
        t,
      ),
    ).toBe(
      'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
    );
  });

  it('reports a tenant that already has a current assignment on create', () => {
    expect(
      assignmentSelectionMessage(
        freshAccounts,
        [assignment('x', 'tenant-a', 'account-b')],
        'tenant-a',
        'account-a',
        t,
      ),
    ).toBe(
      'This tenant already has a billing account. The list has been refreshed; review the current assignment and try again.',
    );
  });

  it('allows a reassign to keep the same tenant and reports a vanished assignment for retry', () => {
    const current = assignment('x', 'tenant-a', 'account-b');
    expect(
      assignmentSelectionMessage(freshAccounts, [current], 'tenant-a', 'account-a', t, 'x'),
    ).toBeUndefined();
    expect(assignmentSelectionMessage(freshAccounts, [], 'tenant-a', 'account-a', t, 'x')).toBe(
      'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
    );
  });
});
