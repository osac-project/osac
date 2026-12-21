import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantSchema,
  TenantState,
} from '@osac/types/private';

import { getTenantSetupStatus, getTenantSetupSteps } from './tenantSetupSteps';

type TenantSetupBilling = Parameters<typeof getTenantSetupSteps>[1];

const createdAt = timestampFromDate(new Date('2026-06-18T13:00:00Z'));
const t = ((key: string, options?: Record<string, string>) =>
  options
    ? Object.entries(options).reduce(
        (text, [name, value]) => text.replace(`{{${name}}}`, value),
        key,
      )
    : key) as TFunction;

const makeTenant = (state = TenantState.SYNCED) =>
  create(TenantSchema, {
    id: 'tenant-a',
    metadata: { creationTimestamp: createdAt },
    status: { state, idpTenantName: 'tenant-a-idp' },
  });

const account = create(BillingAccountSchema, {
  id: 'account-a',
  status: { displayName: 'Production account', state: BillingAccountState.ACTIVE },
});

const assignment = (connectionState: TenantBillingAssignmentConnectionState) =>
  create(TenantBillingAssignmentSchema, {
    id: `assignment-${connectionState}`,
    metadata: { name: `assignment-${connectionState}`, tenant: 'tenant-a' },
    spec: { billingAccount: { id: 'account-a' } },
    status: { connectionState },
  });

const billing = (overrides: Partial<TenantSetupBilling> = {}): TenantSetupBilling => {
  const configured = overrides.configured ?? true;
  const providerState =
    'providerState' in overrides
      ? overrides.providerState
      : configured
        ? BillingProviderState.AVAILABLE
        : BillingProviderState.NOT_CONFIGURED;

  return {
    configured,
    providerState,
    providerStatusIsLoading: false,
    providerStatusError: undefined,
    isLoading: false,
    listError: undefined,
    accounts: [account],
    assignments: [],
    ...overrides,
  };
};

describe('getTenantSetupSteps', () => {
  it('includes tenant creation and the connected account display name in mock order', () => {
    const steps = getTenantSetupSteps(
      makeTenant(),
      billing({
        assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
      }),
      t,
    );

    expect(steps.map(({ type }) => type)).toEqual([
      'tenant-created',
      'billing-account',
      'identity-provider',
    ]);
    expect(steps[0]).toMatchObject({ type: 'tenant-created', timestamp: createdAt });
    expect(steps[1]).toMatchObject({
      type: 'billing-account',
      state: { kind: 'connected', accountName: 'Production account' },
    });
    expect(steps[2]).toMatchObject({
      type: 'identity-provider',
      state: TenantState.SYNCED,
      tenantName: 'tenant-a-idp',
    });
  });

  it('preserves a pending assignment state for its billing step', () => {
    const steps = getTenantSetupSteps(
      makeTenant(),
      billing({ assignments: [assignment(TenantBillingAssignmentConnectionState.PENDING)] }),
      t,
    );

    expect(steps[1]).toMatchObject({ type: 'billing-account', state: { kind: 'pending' } });
  });

  it('keeps the linked account name but does not treat an inactive account as complete', () => {
    const steps = getTenantSetupSteps(
      makeTenant(),
      billing({
        accounts: [
          create(BillingAccountSchema, {
            id: 'account-a',
            status: { displayName: 'Production account', state: BillingAccountState.INACTIVE },
          }),
        ],
        assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
      }),
      t,
    );

    expect(steps[1]).toMatchObject({
      type: 'billing-account',
      state: { kind: 'account-inactive', accountName: 'Production account' },
    });
  });

  it('reports a tenant without a current assignment as not linked', () => {
    const steps = getTenantSetupSteps(makeTenant(), billing(), t);

    expect(steps[1]).toMatchObject({ type: 'billing-account', state: { kind: 'not-linked' } });
  });

  it('omits the billing step when billing is not configured', () => {
    const steps = getTenantSetupSteps(
      makeTenant(),
      billing({
        configured: false,
        assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
      }),
      t,
    );

    expect(steps.map(({ type }) => type)).toEqual(['tenant-created', 'identity-provider']);
  });

  it.each([TenantState.PENDING, TenantState.FAILED])(
    'uses the tenant IDP state and name for %s',
    (state) => {
      const steps = getTenantSetupSteps(makeTenant(state), billing({ configured: false }), t);

      expect(steps.at(-1)).toMatchObject({
        type: 'identity-provider',
        state,
        tenantName: 'tenant-a-idp',
      });
    },
  );
});

describe('getTenantSetupStatus', () => {
  const setupStatus = (state: TenantState, billingData: TenantSetupBilling) => {
    const tenant = makeTenant(state);
    return getTenantSetupStatus(getTenantSetupSteps(tenant, billingData, t), billingData);
  };

  it('is ready when billing is disabled and identity provider sync is complete', () => {
    expect(
      setupStatus(
        TenantState.SYNCED,
        billing({ configured: false, providerState: BillingProviderState.NOT_CONFIGURED }),
      ),
    ).toBe('ready');
  });

  it('is ready when a connected active billing account and identity provider are complete', () => {
    expect(
      setupStatus(
        TenantState.SYNCED,
        billing({ assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)] }),
      ),
    ).toBe('ready');
  });

  it.each([
    ['no assignment', billing()],
    [
      'inactive linked account',
      billing({
        accounts: [
          create(BillingAccountSchema, {
            id: 'account-a',
            status: { displayName: 'Production account', state: BillingAccountState.INACTIVE },
          }),
        ],
        assignments: [assignment(TenantBillingAssignmentConnectionState.CONNECTED)],
      }),
    ],
  ])('needs billing setup with %s while identity provider is synced', (_case, billingData) => {
    expect(setupStatus(TenantState.SYNCED, billingData)).toBe('needs-billing');
  });

  it.each([TenantState.PENDING, TenantState.FAILED, TenantState.UNSPECIFIED])(
    'needs identity provider when sync state is %s',
    (state) => {
      expect(setupStatus(state, billing({ configured: false }))).toBe('needs-identity-provider');
    },
  );

  it('does not report ready while provider status is still loading', () => {
    expect(
      setupStatus(
        TenantState.SYNCED,
        billing({
          configured: false,
          providerState: undefined,
          providerStatusIsLoading: true,
        }),
      ),
    ).toBe('loading');
  });
});
