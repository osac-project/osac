import {
  type QuotaLimit,
  type QuotaLimitRequest,
  QuotaLimitRequestState,
  type QuotaThreshold,
  ServiceTier,
} from '@osac/types';
import { QUOTA_TIER_PREFIXES } from '@osac/ui-components/components/Quota/utils/quotaDimensions';

import { cel } from '../../../api/cel';

export const quotaLimitsFilter = (tenant: string, project?: string) =>
  cel<QuotaLimit>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      project !== undefined ? filter.field('metadata.project').equals(project) : undefined,
    ),
  );

export const quotaThresholdsFilter = (tenant: string, project?: string) =>
  cel<QuotaThreshold>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      project !== undefined ? filter.field('metadata.project').equals(project) : undefined,
    ),
  );

/** Requests for a disabled service tier stay out of every view and count. */
export const enabledQuotaLimitRequestsFilter = (
  tenant: string | undefined,
  enabledServices: readonly ServiceTier[],
) =>
  cel<QuotaLimitRequest>((filter) =>
    filter.and(
      tenant ? filter.field('metadata.tenant').equals(tenant) : undefined,
      ...QUOTA_TIER_PREFIXES.filter(([tier]) => !enabledServices.includes(tier)).map(([, prefix]) =>
        filter.field('spec.dimension').notStartsWith(prefix),
      ),
    ),
  );

export const pendingQuotaLimitRequestsFilter = (
  tenant: string,
  enabledServices: readonly ServiceTier[],
) =>
  cel<QuotaLimitRequest>((filter) =>
    filter.and(
      filter.field('metadata.tenant').equals(tenant),
      filter.field('status.state').equals(QuotaLimitRequestState.PENDING),
      ...QUOTA_TIER_PREFIXES.filter(([tier]) => !enabledServices.includes(tier)).map(([, prefix]) =>
        filter.field('spec.dimension').notStartsWith(prefix),
      ),
    ),
  );
