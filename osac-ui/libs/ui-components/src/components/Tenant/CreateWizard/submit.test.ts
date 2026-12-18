import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import type { TFunction } from 'i18next';
import { describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  type Tenant,
  type TenantBillingAssignment,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
} from '@osac/types/private';

import { tenantDetailsPath } from '../routes';
import {
  type TenantBillingFlowDeps,
  type TenantBillingSubmitContext,
  assignmentChangedMessage,
  assignmentSelectionMessage,
  createAssignmentAfterRevalidation,
  submitTenantWizard,
} from './submit';
import type { TenantValues } from './values';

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
    ).toBe('This tenant already has a billing account. Edit the tenant to change it.');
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
const values = (overrides: Partial<TenantValues> = {}): TenantValues => ({
  name: 'acme-corp',
  primaryDomain: 'acme.example.com',
  additionalDomains: [],
  externalBillingId: '',
  billingChoice: 'link',
  billingProvider: 'm360',
  billingAccountId: 'account-2',
  billingAccountName: 'Second account',
  ...overrides,
});

const linkedAssignment = {
  id: 'assignment-1',
  spec: { billingAccount: { id: 'account-1' } },
} as TenantBillingAssignment;

const originalValues = values({ billingChoice: 'link', billingAccountId: 'account-1' });

const editContext: TenantBillingSubmitContext = {
  tenant: { id: 'tenant-a' } as Tenant,
  currentAssignment: linkedAssignment,
  stepMode: 'available',
  billingStatusFailed: false,
  providerState: BillingProviderState.AVAILABLE,
  originalValues,
};

const flowDeps = (overrides: Partial<TenantBillingFlowDeps> = {}): TenantBillingFlowDeps => ({
  t,
  refetchAccounts: () => Promise.resolve({ isError: false, error: undefined, data: { items: [] } }),
  refetchAssignments: () =>
    Promise.resolve({ isError: false, error: undefined, data: { items: [] } }),
  createAssignment: () => Promise.resolve({}),
  updateAssignment: () => Promise.resolve({}),
  createTenant: () => Promise.resolve({}),
  updateTenant: () => Promise.resolve(undefined),
  resetUpdateError: () => undefined,
  ...overrides,
});

describe('submitTenantWizard', () => {
  it('reports a current assignment that vanished before validating the new account', async () => {
    const updateAssignment = vi.fn(() => Promise.resolve({}));
    const outcome = await submitTenantWizard(
      flowDeps({ updateAssignment }),
      editContext,
      { persistedBillingId: '' },
      { values: values() },
    );

    expect(updateAssignment).not.toHaveBeenCalled();
    expect(outcome).toEqual({
      kind: 'navigate',
      to: tenantDetailsPath('tenant-a'),
      warning: {
        state: 'failed',
        message: assignmentChangedMessage(t),
        operation: 'reassigned',
      },
    });
  });

  it('reports the refreshed account conflict instead of updating the assignment', async () => {
    const updateAssignment = vi.fn(() => Promise.resolve({}));
    const outcome = await submitTenantWizard(
      flowDeps({
        updateAssignment,
        refetchAccounts: () =>
          Promise.resolve({
            isError: false,
            error: undefined,
            data: {
              items: [
                create(BillingAccountSchema, {
                  id: 'account-2',
                  status: { state: BillingAccountState.INACTIVE },
                }),
              ],
            },
          }),
        refetchAssignments: () =>
          Promise.resolve({
            isError: false,
            error: undefined,
            data: { items: [linkedAssignment] },
          }),
      }),
      editContext,
      { persistedBillingId: '' },
      { values: values() },
    );

    expect(updateAssignment).not.toHaveBeenCalled();
    expect(outcome).toEqual({
      kind: 'navigate',
      to: tenantDetailsPath('tenant-a'),
      warning: {
        state: 'failed',
        message:
          'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
        operation: 'reassigned',
      },
    });
  });
});
