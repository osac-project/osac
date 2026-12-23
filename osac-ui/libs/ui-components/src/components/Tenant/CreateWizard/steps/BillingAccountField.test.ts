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
  billingAccountAvailabilityLabel,
  billingAccountSelectOptions,
  isBillingAccountSelectable,
} from './BillingAccountField';

const t = ((key: string, options?: Record<string, string>) =>
  options
    ? Object.entries(options).reduce(
        (text, [name, value]) => text.replace(`{{${name}}}`, value),
        key,
      )
    : key) as TFunction;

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

describe('isBillingAccountSelectable', () => {
  it('allows an active account only when it is not already linked', () => {
    expect(isBillingAccountSelectable(BillingAccountState.ACTIVE, false)).toBe(true);
    expect(isBillingAccountSelectable(BillingAccountState.ACTIVE, true)).toBe(false);
  });

  it.each([BillingAccountState.INACTIVE, BillingAccountState.UNKNOWN, undefined])(
    'does not allow non-active account state %s',
    (state) => {
      expect(isBillingAccountSelectable(state, false)).toBe(false);
    },
  );
});

describe('billingAccountAvailabilityLabel', () => {
  it('labels an already-linked active account', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.ACTIVE, true, t)).toBe(
      'Already linked',
    );
  });

  it('labels an inactive account with text', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.INACTIVE, false, t)).toBe(
      'Billing account inactive',
    );
  });

  it('labels an inactive account as inactive even if it is already linked', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.INACTIVE, true, t)).toBe(
      'Billing account inactive',
    );
  });

  it('labels an unknown or absent state with text', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.UNKNOWN, false, t)).toBe(
      'Billing account state unknown',
    );
    expect(billingAccountAvailabilityLabel(undefined, false, t)).toBe(
      'Billing account state unknown',
    );
  });

  it('does not add a disabled-state label to an available account', () => {
    expect(billingAccountAvailabilityLabel(BillingAccountState.ACTIVE, false, t)).toBeUndefined();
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
