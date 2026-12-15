import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import type { TFunction } from 'i18next';
import { describe, expect, it, vi } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  type Tenant,
  type TenantBillingAssignment,
} from '@osac/types/private';

import { assignmentChangedMessage } from '../../Billing/Assignments/billingAssignment';
import { tenantDetailsPath } from '../routes';
import {
  type BillingStepModeInput,
  type TenantBillingFlowDeps,
  type TenantBillingSubmitContext,
  billingStepModeFor,
  billingValidationModeFor,
  pendingReassignment,
  submitTenantWizard,
} from './billingFlow';
import type { TenantValues } from './values';

const t = ((key: string) => key) as TFunction;

const settled = { isLoading: false, isError: false };
const settledAssignments = { ...settled, isPlaceholderData: false };

const stepModeInput = (overrides: Partial<BillingStepModeInput> = {}): BillingStepModeInput => ({
  isEdit: false,
  providerState: BillingProviderState.AVAILABLE,
  status: settled,
  assignments: settledAssignments,
  accounts: settled,
  hasCurrentAssignment: false,
  ...overrides,
});

describe('billingStepModeFor', () => {
  it('reports the provider status first while registering', () => {
    expect(billingStepModeFor(stepModeInput({ status: { isLoading: true, isError: false } }))).toBe(
      'loading',
    );
    expect(
      billingStepModeFor(
        stepModeInput({
          status: {
            isLoading: false,
            isError: true,
            error: new ConnectError('denied', Code.PermissionDenied),
          },
        }),
      ),
    ).toBe('permission-denied');
    expect(
      billingStepModeFor(
        stepModeInput({ status: { isLoading: false, isError: true, error: new Error('boom') } }),
      ),
    ).toBe('status-error');
  });

  it('maps the provider state to the registration choice', () => {
    expect(billingStepModeFor(stepModeInput())).toBe('available');
    expect(
      billingStepModeFor(stepModeInput({ providerState: BillingProviderState.UNAVAILABLE })),
    ).toBe('unavailable');
    expect(
      billingStepModeFor(stepModeInput({ providerState: BillingProviderState.NOT_CONFIGURED })),
    ).toBe('legacy');
    expect(
      billingStepModeFor(stepModeInput({ providerState: BillingProviderState.UNSPECIFIED })),
    ).toBe('status-error');
    expect(billingStepModeFor(stepModeInput({ providerState: undefined }))).toBe('status-error');
  });

  it('falls back to the free-text step when editing without a provider', () => {
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit: true, providerState: BillingProviderState.NOT_CONFIGURED }),
      ),
    ).toBe('legacy');
  });

  it('waits for the assignment list before the account list', () => {
    const isEdit = true;
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit, assignments: { ...settledAssignments, isLoading: true } }),
      ),
    ).toBe('loading');
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit, assignments: { ...settledAssignments, isPlaceholderData: true } }),
      ),
    ).toBe('loading');
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit, assignments: { ...settledAssignments, isError: true } }),
      ),
    ).toBe('assignment-error');
  });

  it('loads accounts only when an assignment already exists', () => {
    const loadingAccounts = { isLoading: true, isError: false };
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit: true, accounts: loadingAccounts, hasCurrentAssignment: true }),
      ),
    ).toBe('loading');
    expect(
      billingStepModeFor(
        stepModeInput({
          isEdit: true,
          accounts: { isLoading: false, isError: true },
          hasCurrentAssignment: true,
        }),
      ),
    ).toBe('assignment-error');
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit: true, accounts: loadingAccounts, hasCurrentAssignment: false }),
      ),
    ).toBe('available');
  });

  it('reports an unassigned tenant whose provider went away as unavailable', () => {
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit: true, providerState: BillingProviderState.UNAVAILABLE }),
      ),
    ).toBe('unavailable');
    expect(
      billingStepModeFor(
        stepModeInput({
          isEdit: true,
          providerState: BillingProviderState.UNAVAILABLE,
          hasCurrentAssignment: true,
        }),
      ),
    ).toBe('assignment-error');
  });

  it('treats a provider status error while editing as a blocked billing step', () => {
    expect(
      billingStepModeFor(
        stepModeInput({ isEdit: true, status: { isLoading: false, isError: true } }),
      ),
    ).toBe('assignment-error');
  });

  it('reports a denied provider status while editing as permission denied', () => {
    expect(
      billingStepModeFor(
        stepModeInput({
          isEdit: true,
          status: {
            isLoading: false,
            isError: true,
            error: new ConnectError('denied', Code.PermissionDenied),
          },
        }),
      ),
    ).toBe('permission-denied');
    expect(
      billingStepModeFor(
        stepModeInput({
          isEdit: true,
          status: { isLoading: false, isError: true, error: new Error('boom') },
        }),
      ),
    ).toBe('assignment-error');
  });

  it('only requires billing fields when the step is available', () => {
    expect(billingValidationModeFor('available')).toBe('configured');
    expect(billingValidationModeFor('legacy')).toBe('legacy');
    expect(billingValidationModeFor('loading')).toBe('later');
    expect(billingValidationModeFor('assignment-error')).toBe('later');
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

const assignment = {
  id: 'assignment-1',
  spec: { billingAccount: { id: 'account-1' } },
} as TenantBillingAssignment;

const originalValues = values({ billingChoice: 'link', billingAccountId: 'account-1' });

describe('pendingReassignment', () => {
  it('asks before replacing the account of an assigned tenant', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values(),
        originalValues,
      }),
    ).toBe(assignment);
  });

  it('ignores the default choice when the account stays the same', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values({ billingAccountId: 'account-1' }),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('ignores a save that keeps billing for later', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'available',
        values: values({ billingChoice: 'later' }),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('ignores the account choice when the billing step is not available', () => {
    expect(
      pendingReassignment({
        isEdit: true,
        currentAssignment: assignment,
        stepMode: 'assignment-error',
        values: values(),
        originalValues,
      }),
    ).toBeUndefined();
  });

  it('never asks while registering a tenant', () => {
    expect(
      pendingReassignment({
        isEdit: false,
        currentAssignment: undefined,
        stepMode: 'available',
        values: values(),
        originalValues,
      }),
    ).toBeUndefined();
  });
});

const editContext: TenantBillingSubmitContext = {
  tenant: { id: 'tenant-a' } as Tenant,
  currentAssignment: assignment,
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
            data: { items: [assignment] },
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
