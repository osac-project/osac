import { create } from '@bufbuild/protobuf';
import { timestampFromDate } from '@bufbuild/protobuf/wkt';
import { describe, expect, it } from 'vitest';

import {
  BillingAccountSchema,
  BillingAccountState,
  BillingProviderState,
  TenantBillingAssignmentConnectionState,
  TenantBillingAssignmentSchema,
  TenantState,
} from '@osac/types/private';

import type { TenantBilling } from './useTenantBilling';
import { buildTenantListFilter } from './utils';

const makeBilling = (overrides: Partial<TenantBilling> = {}): TenantBilling =>
  ({
    configured: false,
    isProviderUnavailable: false,
    providerState: BillingProviderState.NOT_CONFIGURED,
    providerStatusIsLoading: false,
    providerStatusError: undefined,
    providerName: 'M360',
    accounts: undefined,
    assignments: undefined,
    listError: undefined,
    isLoading: false,
    refetchAccounts: () => Promise.resolve({} as never),
    refetchAssignments: () => Promise.resolve({} as never),
    ...overrides,
  }) as TenantBilling;

const account = create(BillingAccountSchema, {
  id: 'account-a',
  status: { state: BillingAccountState.ACTIVE, displayName: 'Account A' },
});

const connectedAssignment = (tenantId: string) =>
  create(TenantBillingAssignmentSchema, {
    id: `assignment-${tenantId}`,
    metadata: { name: `billing-${tenantId}`, tenant: tenantId },
    spec: { billingAccount: { id: account.id } },
    status: { connectionState: TenantBillingAssignmentConnectionState.CONNECTED },
  });

const billingOff = makeBilling();

const LIVE_TENANT_FILTER = '!has(this.metadata.deletion_timestamp)';
const live = (filter: string | undefined) =>
  filter ? `${LIVE_TENANT_FILTER} && ${filter}` : LIVE_TENANT_FILTER;

const filter = (
  statusFilters: Array<'active' | 'pending'> = [],
  setupFilters: Array<'ready' | 'needs-billing' | 'needs-identity-provider'> = [],
  nameSearch = '',
  billing = billingOff,
) => buildTenantListFilter({ statusFilters, setupFilters, nameSearch, billing });

describe('buildTenantListFilter', () => {
  it.each([
    ['no filters', [], [], '', undefined],
    ['active status', ['active'], [], '', `this.status.state == ${TenantState.SYNCED}`],
    [
      'pending status',
      ['pending'],
      [],
      '',
      `(this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state))`,
    ],
    [
      'both statuses',
      ['active', 'pending'],
      [],
      '',
      `(this.status.state == ${TenantState.SYNCED} || (this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state)))`,
    ],
    ['ready setup', [], ['ready'], '', `this.status.state == ${TenantState.SYNCED}`],
    ['billing setup while billing is off', [], ['needs-billing'], '', 'false'],
    [
      'identity provider setup',
      [],
      ['needs-identity-provider'],
      '',
      `(this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}, ${TenantState.FAILED}] || !has(this.status.state))`,
    ],
    [
      'status, setup and search together',
      ['pending'],
      ['needs-identity-provider'],
      'acme',
      `(this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state)) && (this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}, ${TenantState.FAILED}] || !has(this.status.state)) && this.metadata.name.contains("acme")`,
    ],
  ])('emits CEL for %s', (_name, statusFilters, setupFilters, nameSearch, expected) => {
    expect(
      filter(
        statusFilters as Array<'active' | 'pending'>,
        setupFilters as Array<'ready' | 'needs-billing' | 'needs-identity-provider'>,
        nameSearch,
      ),
    ).toBe(live(expected));
  });

  it('excludes tenants whose deletion was accepted but whose tombstone remains', () => {
    expect(filter()).toBe(LIVE_TENANT_FILTER);
    expect(filter(['active'])).toBe(live(`this.status.state == ${TenantState.SYNCED}`));
  });

  it('filters connected billing status by tenant id and keeps pending activation server-side', () => {
    const billing = makeBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [account],
      assignments: [connectedAssignment('tenant-connected')],
    });

    expect(filter(['active'], [], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in ["tenant-connected"]`),
    );
    expect(filter(['pending'], [], '', billing)).toBe(
      live(
        `((this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state)) || this.status.state == ${TenantState.SYNCED} && this.id != "tenant-connected")`,
      ),
    );
    expect(filter([], ['ready'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in ["tenant-connected"]`),
    );
    expect(filter([], ['needs-billing'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id != "tenant-connected"`),
    );
  });

  it('treats an empty connected assignment set as no active synced tenants', () => {
    const billing = makeBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [account],
      assignments: [],
    });

    expect(filter(['active'], [], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in []`),
    );
    expect(filter(['pending'], [], '', billing)).toBe(
      live(
        `((this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state)) || this.status.state == ${TenantState.SYNCED})`,
      ),
    );
  });

  it('matches synced tenants needing billing when the ready tenant id set is empty', () => {
    const billing = makeBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [account],
      assignments: [],
    });

    expect(filter([], ['needs-billing'], '', billing)).toBe(
      live(`this.status.state == ${TenantState.SYNCED}`),
    );
  });

  it('emits every current-assignment tenant id and ignores expired assignments', () => {
    const tenantIds = Array.from(
      { length: 150 },
      (_, index) => `tenant-${index.toString().padStart(3, '0')}`,
    );
    const expiredAssignment = create(TenantBillingAssignmentSchema, {
      id: 'assignment-expired',
      metadata: { name: 'billing-tenant-expired', tenant: 'tenant-expired' },
      spec: { billingAccount: { id: account.id } },
      status: {
        connectionState: TenantBillingAssignmentConnectionState.CONNECTED,
        effectiveToTimestamp: timestampFromDate(new Date('2026-10-15T00:00:00Z')),
      },
    });
    const billing = makeBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: [account],
      assignments: [...tenantIds.map(connectedAssignment), expiredAssignment],
    });

    const result = filter(['active'], [], '', billing);
    const idsMatch = result?.match(/this\.id in \[(.*)\]$/)?.[1];
    const emittedIds = idsMatch ? (JSON.parse(`[${idsMatch}]`) as string[]) : [];

    expect(emittedIds).toEqual(tenantIds);
    expect(emittedIds).not.toContain('tenant-expired');
  });

  it('uses current assignments for activation while billing is unavailable and waits for loading lists', () => {
    const unavailableBilling = makeBilling({
      configured: true,
      providerState: BillingProviderState.UNAVAILABLE,
      accounts: [],
      assignments: [],
    });
    const loadingBilling = makeBilling({
      configured: true,
      providerState: BillingProviderState.AVAILABLE,
      accounts: undefined,
      assignments: undefined,
      accountsIsLoading: true,
      assignmentsIsLoading: true,
      isLoading: true,
    });

    expect(filter(['active'], [], '', unavailableBilling)).toBe(
      live(`this.status.state == ${TenantState.SYNCED} && this.id in []`),
    );
    expect(filter(['pending'], [], '', unavailableBilling)).toBe(
      live(
        `((this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state)) || this.status.state == ${TenantState.SYNCED})`,
      ),
    );
    expect(filter(['active'], [], '', loadingBilling)).toBe(live('false'));
    expect(filter(['pending'], [], '', loadingBilling)).toBe(
      live(
        `(this.status.state in [${TenantState.UNSPECIFIED}, ${TenantState.PENDING}] || !has(this.status.state))`,
      ),
    );
  });
});
