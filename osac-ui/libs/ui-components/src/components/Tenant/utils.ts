import type { TFunction } from 'i18next';

import { type Tenant, TenantState } from '@osac/types/private';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';

import { type TenantActivationBilling, deriveTenantActivationStatus } from './tenantActivation';
import { getTenantSetupStatus, getTenantSetupSteps } from './tenantSetupSteps';
import type { TenantBilling } from './useTenantBilling';
import { isCurrentAssignment } from '../Billing/Assignments/billingAssignment';

export const TENANT_STATUS_FILTER_VALUES = ['active', 'pending'] as const;
export type TenantStatusFilterValue = (typeof TENANT_STATUS_FILTER_VALUES)[number];

export const TENANT_SETUP_FILTER_VALUES = [
  'ready',
  'needs-billing',
  'needs-identity-provider',
] as const;
export type TenantSetupFilterValue = (typeof TENANT_SETUP_FILTER_VALUES)[number];

// Keep the existing lifecycle query parameter for bookmarked tenant lists.
export const STATUS_FILTER_PARAM = 'state';
export const SETUP_FILTER_PARAM = 'setup';

export const isTenantStatusFilterValue = (value: string): value is TenantStatusFilterValue =>
  TENANT_STATUS_FILTER_VALUES.includes(value as TenantStatusFilterValue);

export const isTenantSetupFilterValue = (value: string): value is TenantSetupFilterValue =>
  TENANT_SETUP_FILTER_VALUES.includes(value as TenantSetupFilterValue);

export const getTenantStatusLabels = (t: TFunction): Record<TenantStatusFilterValue, string> => ({
  active: t('Active'),
  pending: t('Pending activation'),
});

/**
 * Deletion is asynchronous: the tenant record survives until the hub resources
 * and provisioning jobs are torn down. Excluding it from the list keeps a
 * deleted tenant visible only until the delete request is accepted, matching
 * how the billing views drop it.
 */
const NOT_DELETING_FILTER = '!has(this.metadata.deletion_timestamp)' as CelFilter<Tenant>;

export const getTenantSetupLabels = (t: TFunction): Record<TenantSetupFilterValue, string> => ({
  ready: t('Ready for provisioning'),
  'needs-billing': t('Needs billing setup'),
  'needs-identity-provider': t('Needs identity provider'),
});

type TenantListFilterBilling = TenantActivationBilling &
  Pick<TenantBilling, 'configured' | 'isLoading' | 'listError'>;

interface BuildTenantListFilterOptions {
  statusFilters: readonly TenantStatusFilterValue[];
  setupFilters: readonly TenantSetupFilterValue[];
  nameSearch: string;
  billing: TenantListFilterBilling;
}

const getAssignmentTenantIds = (billing: TenantListFilterBilling): string[] => {
  // Every page of current assignments is loaded, so no tenant id needs to be dropped.
  return [
    ...new Set(
      (billing.assignments ?? [])
        .filter(isCurrentAssignment)
        .map((assignment) => assignment.metadata?.tenant)
        .filter((tenantId): tenantId is string => Boolean(tenantId)),
    ),
  ].sort();
};

const getSetupStatusForTenant = (
  tenantId: string,
  state: TenantState,
  billing: TenantListFilterBilling,
) => {
  const tenant = { id: tenantId, status: { state } } as Tenant;
  return getTenantSetupStatus(getTenantSetupSteps(tenant, billing), billing);
};

export const buildTenantListFilter = ({
  statusFilters,
  setupFilters,
  nameSearch,
  billing,
}: BuildTenantListFilterOptions) =>
  cel<Tenant>((b) => {
    const statusState = b.field('status.state');
    const synced = statusState.equals(TenantState.SYNCED);
    const pendingState = b.or(
      statusState.isIn([TenantState.UNSPECIFIED, TenantState.PENDING]),
      '!has(this.status.state)' as CelFilter<Tenant>,
    );
    const needsIdentityProvider = b.or(
      statusState.isIn([TenantState.UNSPECIFIED, TenantState.PENDING, TenantState.FAILED]),
      '!has(this.status.state)' as CelFilter<Tenant>,
    );

    const assignmentTenantIds = getAssignmentTenantIds(billing);
    const syncedActivationWithoutAssignment = deriveTenantActivationStatus(
      '',
      TenantState.SYNCED,
      billing,
    );
    const activeTenantIds = assignmentTenantIds.filter(
      (tenantId) =>
        deriveTenantActivationStatus(tenantId, TenantState.SYNCED, billing) === 'active',
    );

    const statusPredicates = statusFilters.map((filter) => {
      if (filter === 'active') {
        if (syncedActivationWithoutAssignment === 'active') {
          return synced;
        }
        if (
          syncedActivationWithoutAssignment === 'pending' ||
          syncedActivationWithoutAssignment === 'billing-setup'
        ) {
          return b.and(synced, b.field('id').isIn(activeTenantIds));
        }
        return b.or();
      }

      if (
        syncedActivationWithoutAssignment === 'pending' ||
        syncedActivationWithoutAssignment === 'billing-setup'
      ) {
        const syncedWithoutConnectedAssignment = b.and(
          synced,
          ...activeTenantIds.map((tenantId) => b.field('id').notEquals(tenantId)),
        );
        return b.or(pendingState, syncedWithoutConnectedAssignment);
      }
      return pendingState;
    });

    const defaultSetupStatus = getSetupStatusForTenant('', TenantState.SYNCED, billing);
    const readyTenantIds =
      defaultSetupStatus === 'needs-billing'
        ? assignmentTenantIds.filter(
            (tenantId) =>
              getSetupStatusForTenant(tenantId, TenantState.SYNCED, billing) === 'ready',
          )
        : [];

    const setupPredicates = setupFilters.map((filter) => {
      switch (filter) {
        case 'ready':
          if (defaultSetupStatus === 'ready') {
            return synced;
          }
          if (defaultSetupStatus === 'needs-billing') {
            return b.and(synced, b.field('id').isIn(readyTenantIds));
          }
          return b.or();
        case 'needs-billing':
          if (!billing.configured || defaultSetupStatus !== 'needs-billing') {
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
      statusPredicates.length === 1
        ? statusPredicates[0]
        : statusPredicates.length > 1
          ? b.or(...statusPredicates)
          : undefined,
      setupPredicates.length === 1
        ? setupPredicates[0]
        : setupPredicates.length > 1
          ? b.or(...setupPredicates)
          : undefined,
      nameSearch ? b.field('metadata.name').contains(nameSearch) : undefined,
    );
  });
