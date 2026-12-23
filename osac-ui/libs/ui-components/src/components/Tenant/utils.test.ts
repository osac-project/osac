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
  TenantState,
} from '@osac/types/private';

import { buildTenantListFilter } from './utils';
import { makeTenantBilling } from '../../test-utils/tenantBillingFixture';

const activeAccount = create(BillingAccountSchema, {
  id: 'account-a',
  status: { state: BillingAccountState.ACTIVE, displayName: 'Account A' },
});

const connectedAssignment = (tenantId: string) =>
  create(TenantBillingAssignmentSchema, {
    id: `assignment-${tenantId}`,
    metadata: { name: `billing-${tenantId}`, tenant: tenantId },
    spec: { billingAccount: { id: activeAccount.id } },
    status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
  });

const billingOff = makeTenantBilling({
  configured: false,
  providerState: BillingProviderState.NOT_CONFIGURED,
  accounts: undefined,
  assignments: undefined,
});

const LIVE_TENANT_FILTER = 'this.metadata.deletion_timestamp == null';
const t = ((key: string) => key) as TFunction;
const live = (filter: string | undefined) =>
  filter ? `${LIVE_TENANT_FILTER} && ${filter}` : LIVE_TENANT_FILTER;

const filter = (
  stateFilters: Array<'synced' | 'pending' | 'failed'> = [],
  setupFilters: Array<'ready' | 'needs-billing' | 'needs-identity-provider'> = [],
  nameSearch = '',
  billing = billingOff,
) => buildTenantListFilter({ stateFilters, setupFilters, nameSearch, billing, t });

describe('buildTenantListFilter', () => {
  it.each([
    ['no filters', [], [], '', undefined],
    ['synced state', ['synced'], [], '', `this.status.state in [${TenantState.SYNCED}]`],
    ['pending state', ['pending'], [], '', `this.status.state in [${TenantState.PENDING}]`],
    ['failed state', ['failed'], [], '', `this.status.state in [${TenantState.FAILED}]`],
    [
      'multiple states',
      ['synced', 'failed'],
      [],
      '',
      `this.status.state in [${TenantState.SYNCED}, ${TenantState.FAILED}]`,
    ],
    [
      'ready setup when billing is off',
      [],
      ['ready'],
      '',
      `this.status.state == ${TenantState.SYNCED}`,
    ],
    ['billing setup while billing is off', [], ['needs-billing'], '', 'false'],
    [
      'identity provider setup',
      [],
      ['needs-identity-provider'],
      '',
      `(this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}, ${TenantState.FAILED}] || !has(this.status.state))`,
    ],
    [
      'state, setup and search together',
      ['pending'],
      ['needs-identity-provider'],
      'acme',
      `this.status.state in [${TenantState.PENDING}] && (this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}, ${TenantState.FAILED}] || !has(this.status.state)) && this.metadata.name.contains("acme")`,
    ],
  ])('emits CEL for %s', (_name, stateFilters, setupFilters, nameSearch, expected) => {
    expect(
      filter(
        stateFilters as Array<'synced' | 'pending' | 'failed'>,
        setupFilters as Array<'ready' | 'needs-billing' | 'needs-identity-provider'>,
        nameSearch,
      ),
    ).toBe(live(expected));
  });

  it('excludes tenants whose delete is still in progress', () => {
    expect(filter()).toBe(LIVE_TENANT_FILTER);
  });

  it('uses active current assignments for ready and treats other synced tenants as needing billing', () => {
    const pendingAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-pending',
      metadata: { tenant: 'tenant-pending' },
      spec: { billingAccount: { id: activeAccount.id } },
      status: { connectionState: TenantBillingAssignmentConnectionState.PENDING },
    });
    const billing = makeTenantBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [activeAccount],
      assignments: [connectedAssignment('tenant-connected'), pendingAssignment],
    });

    expect(filter([], ['ready'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in ["tenant-connected"]`),
    );
    expect(filter([], ['needs-billing'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id != "tenant-connected"`),
    );
  });

  it('does not classify setup filters while configured billing data is loading', () => {
    const billing = makeTenantBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: undefined,
      assignments: undefined,
      isLoading: true,
    });

    expect(filter([], ['ready'], '', billing)).toBe(live('false'));
    expect(filter([], ['needs-billing'], '', billing)).toBe(live('false'));
  });

  it('ignores expired billing assignments when building setup predicates', () => {
    const expiredAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-expired',
      metadata: { name: 'billing-expired', tenant: 'tenant-expired' },
      spec: { billingAccount: { id: activeAccount.id } },
      status: {
        connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
        effectiveToTimestamp: timestampFromDate(new Date('2026-10-15T00:00:00Z')),
      },
    });
    const billing = makeTenantBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [activeAccount],
      assignments: [connectedAssignment('tenant-connected'), expiredAssignment],
    });

    expect(filter([], ['ready'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in ["tenant-connected"]`),
    );
  });
});
