import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantState,
} from '@osac/types/private';

import { type TenantActivationBilling, deriveTenantActivationStatus } from './tenantActivation';

const account = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Account A', state: BillingAccountState.ACTIVE },
});

const assignment = (connectionState: TenantBillingAssignmentConnectionState) =>
  create(TenantBillingAssignmentSchema, {
    id: 'assignment-a',
    metadata: { name: 'assignment-a', tenant: 'tenant-a' },
    spec: { billingAccount: { id: 'account-a' } },
    status: { connectionState },
  });

const billing = (overrides: Partial<TenantActivationBilling> = {}): TenantActivationBilling => ({
  providerState: BillingProviderState.AVAILABLE,
  providerStatusIsLoading: false,
  providerStatusError: undefined,
  accountsIsLoading: false,
  accountsError: undefined,
  assignmentsIsLoading: false,
  assignmentsError: undefined,
  accounts: [account],
  assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
  ...overrides,
});

describe('deriveTenantActivationStatus', () => {
  it.each([
    ['IDP failed despite a connected account', TenantState.FAILED, billing(), 'failed'],
    ['IDP pending', TenantState.PENDING, billing(), 'pending'],
    ['IDP unspecified', TenantState.UNSPECIFIED, billing(), 'pending'],
    ['IDP state missing', undefined, billing(), 'pending'],
    [
      'billing not configured',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.NOT_CONFIGURED,
        accounts: undefined,
        assignments: undefined,
      }),
      'active',
    ],
    ['connected current assignment', TenantState.SYNCED, billing(), 'active'],
    ['no current assignment', TenantState.SYNCED, billing({ assignments: [] }), 'billing-setup'],
    [
      'pending assignment',
      TenantState.SYNCED,
      billing({ assignments: [assignment(TenantBillingAssignmentConnectionState.PENDING)] }),
      'pending',
    ],
    [
      'failed assignment',
      TenantState.SYNCED,
      billing({ assignments: [assignment(TenantBillingAssignmentConnectionState.FAILED)] }),
      'pending',
    ],
    [
      'assignment without a connected state',
      TenantState.SYNCED,
      billing({ assignments: [assignment(TenantBillingAssignmentConnectionState.UNSPECIFIED)] }),
      'pending',
    ],
    [
      'connected assignment to inactive account',
      TenantState.SYNCED,
      billing({
        accounts: [
          create(BillingAccountSchema, {
            id: 'account-a',
            status: { displayName: 'Account A', state: BillingAccountState.INACTIVE },
          }),
        ],
      }),
      'pending',
    ],
    [
      'connected assignment with unknown account state',
      TenantState.SYNCED,
      billing({ accounts: [] }),
      'pending',
    ],
    [
      'billing provider unavailable with a connected assignment',
      TenantState.SYNCED,
      billing({ providerState: BillingProviderState.UNAVAILABLE }),
      'active',
    ],
    [
      'billing provider unavailable with no current assignment',
      TenantState.SYNCED,
      billing({ providerState: BillingProviderState.UNAVAILABLE, assignments: [] }),
      'billing-setup',
    ],
    [
      'unknown provider state',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.UNSPECIFIED,
        accounts: undefined,
        assignments: undefined,
      }),
      'loading',
    ],
    [
      'provider status error',
      TenantState.SYNCED,
      billing({ providerState: undefined, providerStatusError: new Error('failed') }),
      'error',
    ],
    [
      'provider status unavailable without an in-flight request',
      TenantState.SYNCED,
      billing({ providerState: undefined, providerStatusIsLoading: false }),
      'loading',
    ],
    [
      'assignment list error',
      TenantState.SYNCED,
      billing({ assignments: undefined, assignmentsError: new Error('failed') }),
      'error',
    ],
    [
      'assignment list error while the provider is unavailable',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.UNAVAILABLE,
        assignments: undefined,
        assignmentsError: new Error('failed'),
      }),
      'error',
    ],
    [
      'account list error with a connected assignment',
      TenantState.SYNCED,
      billing({ accounts: undefined, accountsError: new Error('failed') }),
      'error',
    ],
    [
      'account list error with no current assignment',
      TenantState.SYNCED,
      billing({
        accounts: undefined,
        accountsError: new Error('failed'),
        assignments: [],
      }),
      'error',
    ],
    [
      'account list error while the provider is unavailable with no current assignment',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.UNAVAILABLE,
        accounts: undefined,
        accountsError: new Error('failed'),
        assignments: [],
      }),
      'error',
    ],
    [
      'provider state still loading',
      TenantState.SYNCED,
      billing({ providerState: undefined, providerStatusIsLoading: true }),
      'loading',
    ],
    [
      'configured billing lists still loading',
      TenantState.SYNCED,
      billing({ assignmentsIsLoading: true, assignments: undefined }),
      'loading',
    ],
    [
      'account list still loading with a connected assignment',
      TenantState.SYNCED,
      billing({ accountsIsLoading: true, accounts: undefined }),
      'loading',
    ],
    [
      'account list still loading with no current assignment',
      TenantState.SYNCED,
      billing({ accountsIsLoading: true, accounts: undefined, assignments: [] }),
      'billing-setup',
    ],
    [
      'configured billing lists have no data and are not loading',
      TenantState.SYNCED,
      billing({ accounts: undefined }),
      'loading',
    ],
    [
      'unspecified IDP state while billing queries are disabled or pending',
      TenantState.UNSPECIFIED,
      billing({
        providerState: undefined,
        providerStatusIsLoading: true,
        accounts: undefined,
        assignments: undefined,
      }),
      'pending',
    ],
  ])('returns %s as %s', (_case, state, billingData, expected) => {
    expect(deriveTenantActivationStatus('tenant-a', state, billingData)).toBe(expected);
  });
});
