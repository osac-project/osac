// Ported from krisv/ai-grid-cloud-provider-poc src/app/utilities/maasGovernanceNavigation.ts at 62319b8.
// Adapted from opendatahub-io/odh-dashboard
// packages/maas/frontend/src/app/utilities/maasGovernanceNavigation.ts
// upstream commit: 8051fbbea117457b4da4074fb2856b732e6677a4
// The authorization policy URLs are not ported: the PoC has no routes for them.
import type { NotFound } from '../components/LoadError';

export type GovernanceSection = 'subscriptions';

export const getSectionUrl = (section: GovernanceSection): string => `/${section}`;

export const getSubscriptionViewUrl = (
  name: string,
  listPath = getSectionUrl('subscriptions'),
): string => `${listPath}/view/${encodeURIComponent(name)}`;

export const getSubscriptionEditUrl = (
  name: string,
  listPath = getSectionUrl('subscriptions'),
): string => `${listPath}/edit/${encodeURIComponent(name)}`;

export const getSubscriptionCreateUrl = (listPath = getSectionUrl('subscriptions')): string =>
  `${listPath}/create`;

/** A same-origin path from router state's returnTo, or undefined. */
export const getReturnToFromState = (state: unknown): string | undefined => {
  if (state == null || typeof state !== 'object' || !('returnTo' in state)) {
    return undefined;
  }
  const { returnTo } = state as { returnTo: unknown };
  if (typeof returnTo === 'string' && returnTo.startsWith('/') && !returnTo.startsWith('//')) {
    return returnTo;
  }
  return undefined;
};

export const getBackUrl = (state: unknown, listPath: string): string =>
  getReturnToFromState(state) ?? listPath;

/** What a subscription page says when there is no such subscription; the way back is `listPath`. */
export const subscriptionNotFound = (name: string, listPath: string): NotFound => ({
  what: 'Subscription',
  name,
  listPath,
  listLabel: 'Subscriptions',
});
