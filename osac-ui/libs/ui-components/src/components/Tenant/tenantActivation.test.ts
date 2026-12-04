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
  isLoading: false,
  listError: undefined,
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
    ['no current assignment', TenantState.SYNCED, billing({ assignments: [] }), 'pending'],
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
      'billing provider unavailable',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.UNAVAILABLE,
        accounts: undefined,
        assignments: undefined,
      }),
      'active',
    ],
    [
      'unknown provider state',
      TenantState.SYNCED,
      billing({
        providerState: BillingProviderState.UNSPECIFIED,
        accounts: undefined,
        assignments: undefined,
      }),
      'active',
    ],
    [
      'provider status error',
      TenantState.SYNCED,
      billing({ providerState: undefined, providerStatusError: new Error('failed') }),
      'active',
    ],
    [
      'provider status unavailable without an in-flight request',
      TenantState.SYNCED,
      billing({ providerState: undefined, providerStatusIsLoading: false }),
      'active',
    ],
    [
      'billing list error',
      TenantState.SYNCED,
      billing({ listError: new Error('failed') }),
      'active',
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
      billing({ isLoading: true }),
      'loading',
    ],
    [
      'configured billing lists have no data and are not loading',
      TenantState.SYNCED,
      billing({ accounts: undefined }),
      'active',
    ],
    [
      'unspecified IDP state while billing queries are disabled or pending',
      TenantState.UNSPECIFIED,
      billing({
        providerState: undefined,
        providerStatusIsLoading: true,
        isLoading: false,
        accounts: undefined,
        assignments: undefined,
      }),
      'pending',
    ],
  ])('returns %s as %s', (_case, state, billingData, expected) => {
    expect(deriveTenantActivationStatus('tenant-a', state, billingData)).toBe(expected);
  });
});
