import type { TFunction } from 'i18next';

import { BillingProviderState, type Tenant, TenantState } from '@osac/types/private';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

import { tenantBillingState } from './tenantBilling';
import type { TenantBilling } from './useTenantBilling';
import { isCurrentAssignment } from '../Billing/Assignments/billingAssignment';

export const STATE_FILTER_VALUES = ['synced', 'pending', 'failed'] as const;
export type TenantStateFilterValue = (typeof STATE_FILTER_VALUES)[number];

export const TENANT_SETUP_FILTER_VALUES = [
  'ready',
  'needs-billing',
  'needs-identity-provider',
] as const;
export type TenantSetupFilterValue = (typeof TENANT_SETUP_FILTER_VALUES)[number];

export const STATE_FILTER_PARAM = 'state';
export const SETUP_FILTER_PARAM = 'setup';

export const isTenantStateFilterValue = (value: string): value is TenantStateFilterValue =>
  STATE_FILTER_VALUES.includes(value as TenantStateFilterValue);

export const isTenantSetupFilterValue = (value: string): value is TenantSetupFilterValue =>
  TENANT_SETUP_FILTER_VALUES.includes(value as TenantSetupFilterValue);

export const TENANT_STATE_FILTER_TO_ENUM: Record<TenantStateFilterValue, TenantState> = {
  synced: TenantState.SYNCED,
  pending: TenantState.PENDING,
  failed: TenantState.FAILED,
};

export const getTenantStateLabels = (t: TFunction): Record<TenantState, string> => ({
  [TenantState.UNSPECIFIED]: t('Unspecified'),
  [TenantState.PENDING]: t('Pending'),
  [TenantState.SYNCED]: t('Synced'),
  [TenantState.FAILED]: t('Failed'),
});

/**
 * Deletion is asynchronous: the tenant record survives until the hub resources
 * and provisioning jobs are torn down. Excluding it from the list keeps a
 * deleted tenant visible only until the delete request is accepted, matching
 * how the billing views drop it.
 */
const NOT_DELETING_FILTER = 'this.metadata.deletion_timestamp == null' as CelFilter<Tenant>;

export const getTenantSetupLabels = (t: TFunction): Record<TenantSetupFilterValue, string> => ({
  ready: t('Ready for provisioning'),
  'needs-billing': t('Needs billing setup'),
  'needs-identity-provider': t('Needs identity provider'),
});

type TenantListFilterBilling = Pick<
  TenantBilling,
  | 'configured'
  | 'providerState'
  | 'providerStatusIsLoading'
  | 'providerStatusError'
  | 'isLoading'
  | 'listError'
  | 'accounts'
  | 'assignments'
>;

interface BuildTenantListFilterOptions {
  stateFilters: readonly TenantStateFilterValue[];
  setupFilters: readonly TenantSetupFilterValue[];
  nameSearch: string;
  billing: TenantListFilterBilling;
  t: TFunction;
}

const getCurrentAssignmentTenantIds = (billing: TenantListFilterBilling): string[] =>
  [
    ...new Set(
      (billing.assignments ?? [])
        .filter(isCurrentAssignment)
        .map((assignment) => assignment.metadata?.tenant)
        .filter((tenantId): tenantId is string => Boolean(tenantId)),
    ),
  ].sort();

const isBillingProviderNotConfigured = (billing: TenantListFilterBilling): boolean =>
  !billing.configured &&
  !billing.providerStatusIsLoading &&
  !billing.isLoading &&
  !billing.providerStatusError &&
  billing.providerState === BillingProviderState.NOT_CONFIGURED;

const isConfiguredBillingReady = (billing: TenantListFilterBilling): boolean =>
  billing.configured &&
  !billing.providerStatusIsLoading &&
  !billing.providerStatusError &&
  !billing.isLoading &&
  !billing.listError &&
  (billing.providerState === BillingProviderState.AVAILABLE ||
    billing.providerState === BillingProviderState.UNAVAILABLE) &&
  billing.accounts !== undefined &&
  billing.assignments !== undefined;

const getReadyTenantIds = (billing: TenantListFilterBilling, t: TFunction): string[] =>
  getCurrentAssignmentTenantIds(billing).filter(
    (tenantId) => tenantBillingState(tenantId, billing, t).kind === 'connected',
  );

export const buildTenantListFilter = ({
  stateFilters,
  setupFilters,
  nameSearch,
  billing,
  t,
}: BuildTenantListFilterOptions) =>
  cel<Tenant>((b) => {
    const statusState = b.field('status.state');
    const synced = statusState.equals(TenantState.SYNCED);
    const needsIdentityProvider = b.or(
      statusState.isIn([TenantState.UNSPECIFIED, TenantState.PENDING, TenantState.FAILED]),
      b.notHas('status.state'),
    );

    const stateFilter = stateFilters.length
      ? b
          .field('status.state')
          .isIn(stateFilters.map((value) => TENANT_STATE_FILTER_TO_ENUM[value]))
      : undefined;
    const readyTenantIds = isConfiguredBillingReady(billing) ? getReadyTenantIds(billing, t) : [];

    const setupPredicates = setupFilters.map((filter) => {
      switch (filter) {
        case 'ready':
          if (isBillingProviderNotConfigured(billing)) {
            return synced;
          }
          if (isConfiguredBillingReady(billing)) {
            return b.and(synced, b.field('id').isIn(readyTenantIds));
          }
          return b.or();
        case 'needs-billing':
          if (!isConfiguredBillingReady(billing)) {
            return b.or();
          }
          return b.and(
            synced,
            ...readyTenantIds.map((tenantId) => b.field('id').notEquals(tenantId)),
          );
        case 'needs-identity-provider':
          return needsIdentityProvider;
      }
    });

    return b.and(
      NOT_DELETING_FILTER,
      stateFilter,
      setupPredicates.length === 1
        ? setupPredicates[0]
        : setupPredicates.length > 1
          ? b.or(...setupPredicates)
          : undefined,
      nameSearch ? b.field('metadata.name').contains(nameSearch) : undefined,
    );
  });
