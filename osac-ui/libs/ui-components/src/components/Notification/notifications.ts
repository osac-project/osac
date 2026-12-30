import {
  type Notification,
  NotificationKind,
  type NotificationObjectReference,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationSubscriptionDelivery,
} from '@osac/types';

import { type CelFilter, type CelObjectRefArm, cel } from '../../api/cel';

export const ANNOUNCEMENT_TYPE_BROADCAST = 'osac.notification.announcement.broadcast';

export const NEWEST_FIRST_ORDER = 'metadata.creation_timestamp desc';

export const byCreationTimestampDesc = (
  a: { metadata?: { creationTimestamp?: { seconds: bigint } } },
  b: { metadata?: { creationTimestamp?: { seconds: bigint } } },
): number =>
  Number(
    (b.metadata?.creationTimestamp?.seconds ?? 0n) - (a.metadata?.creationTimestamp?.seconds ?? 0n),
  );

type NotificationsListFilterCriteria = {
  kind?: NotificationKind;
  severity?: NotificationSeverity[];
  state?: NotificationState[];
  search?: string;
};

/** Builds the List filter; undefined means no criteria. */
export const notificationsListFilter = (
  criteria: NotificationsListFilterCriteria,
): CelFilter<Notification> | undefined => {
  const search = criteria.search?.trim();
  const hasCriteria = Boolean(
    criteria.kind !== undefined || criteria.severity?.length || criteria.state?.length || search,
  );

  if (!hasCriteria) {
    return undefined;
  }

  return cel<Notification>((filter) => {
    const clauses: CelFilter<Notification>[] = [];

    if (criteria.kind !== undefined) {
      clauses.push(filter.field('spec.kind').equals(criteria.kind));
    }
    if (criteria.severity?.length) {
      clauses.push(filter.field('spec.severity').isIn(criteria.severity));
    }
    if (criteria.state?.length) {
      clauses.push(filter.field('spec.state').isIn(criteria.state));
    }
    if (search) {
      clauses.push(
        filter.or(
          filter.field('spec.title').contains(search),
          filter.field('spec.description').contains(search),
        ),
      );
    }

    return filter.and(...clauses);
  });
};

/** Own rows only; masters are included for the admin roles. */
export const myRowsListFilter = (username: string): CelFilter<Notification> | undefined =>
  cel<Notification>((filter) => filter.field('spec.recipientId').equals(username));

/** One filter shared by the mark-all update and its count query. */
export const markAllAsReadFilter = (
  username: string,
  criteria: Pick<NotificationsListFilterCriteria, 'severity' | 'search'>,
): CelFilter<Notification> => {
  const filter = cel<Notification>((builder) =>
    builder.and(
      builder.field('spec.recipientId').equals(username),
      builder.field('spec.state').equals(NotificationState.UNREAD),
      notificationsListFilter(criteria),
    ),
  );
  if (filter === undefined) {
    throw new Error(`markAllAsReadFilter: the predicate for ${username} is unexpectedly empty`);
  }
  return filter;
};

/** Deliveries for one subscription. */
export const subscriptionDeliveriesFilter = (
  subscriptionId: string,
): CelFilter<NotificationSubscriptionDelivery> | undefined =>
  cel<NotificationSubscriptionDelivery>((filter) =>
    filter.field('spec.subscription.id').equals(subscriptionId),
  );

/** Notifications whose severity is one of the given values. */
export const severityInFilter = (
  severities: readonly NotificationSeverity[],
): CelFilter<Notification> | undefined =>
  cel<Notification>((filter) => filter.field('spec.severity').isIn(severities));

/** The flows a subscription filter can match, keyed by the spec.object oneof arm. */
export type SubscriptionResourceType = Extract<
  CelObjectRefArm<Notification, 'spec.object'>,
  'computeInstance' | 'bareMetalInstance' | 'cluster'
>;

/** The structured match form the wizard edits; compose and the summary derive from it. */
export type SubscriptionMatch =
  | {
      mode: 'category';
      category: SubscriptionResourceType;
      severities: readonly NotificationSeverity[];
    }
  | {
      mode: 'resource';
      resourceType: SubscriptionResourceType;
      resourceId: string;
      severities: readonly NotificationSeverity[];
    }
  | {
      mode: 'custom';
      expression: string;
    };

/** Unwraps a composed filter; throws when the result is empty. */
const requiredFilter = (filter: CelFilter<Notification> | undefined): CelFilter<Notification> => {
  if (filter === undefined) {
    throw new Error('the composed filter is empty but its first clause is static');
  }
  return filter;
};

/** Composes the server-stored filter from the match form; an empty severity list means every severity. */
export const composeSubscriptionFilter = (match: SubscriptionMatch): string => {
  switch (match.mode) {
    case 'category':
      return requiredFilter(
        cel<Notification>((filter) =>
          filter.and(
            filter.objectRef('spec.object', match.category).any(),
            match.severities.length > 0 ? severityInFilter(match.severities) : undefined,
          ),
        ),
      );
    case 'resource':
      return requiredFilter(
        cel<Notification>((filter) =>
          filter.and(
            filter.objectRef('spec.object', match.resourceType).idEquals(match.resourceId),
            match.severities.length > 0 ? severityInFilter(match.severities) : undefined,
          ),
        ),
      );
    case 'custom':
      return match.expression;
  }
};

/** Master announcements only; scope pins platform or tenant. */
export const masterAnnouncementsFilter = (scope?: NotificationScope): CelFilter<Notification> =>
  requiredFilter(
    cel<Notification>((filter) =>
      filter.and(
        filter.field('spec.kind').equals(NotificationKind.ANNOUNCEMENT),
        filter.field('spec.recipientId').equals(''),
        scope === undefined ? undefined : filter.field('spec.scope').equals(scope),
      ),
    ),
  );

// Oneof case names as generated by protobuf-es (camelCase).
export const notificationResourcePath = (
  ref: NotificationObjectReference | undefined,
): string | undefined => {
  const object = ref?.object;
  switch (object?.case) {
    case 'cluster':
      return `/clusters/${encodeURIComponent(object.value.id)}`;
    case 'computeInstance':
      return `/vms/${encodeURIComponent(object.value.id)}`;
    case 'bareMetalInstance':
      return `/bare-metal/${encodeURIComponent(object.value.id)}`;
    case 'subnet':
      return `/networking/subnets/${encodeURIComponent(object.value.id)}`;
    case 'virtualNetwork':
      return `/networking/virtual-networks/${encodeURIComponent(object.value.id)}`;
    // No external-IP details route; the id is unused.
    case 'externalIp':
      return '/networking/external-ips';
    default:
      return undefined;
  }
};
