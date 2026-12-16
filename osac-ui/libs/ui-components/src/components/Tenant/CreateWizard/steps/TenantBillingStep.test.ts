import { Code, ConnectError } from '@connectrpc/connect';
import { describe, expect, it } from 'vitest';

import { BillingProviderState } from '@osac/types/private';

import { type BillingStepModeInput, billingStepModeFor } from './TenantBillingStep';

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
});
