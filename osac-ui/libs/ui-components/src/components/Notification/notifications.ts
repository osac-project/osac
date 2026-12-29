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

/** Type of the master announcements the Announcements tab sends. */
export const ANNOUNCEMENT_TYPE_BROADCAST = 'osac.notification.announcement.broadcast';

/** Newest first: the shared order for every notifications list query. */
export const NEWEST_FIRST_ORDER = 'metadata.creation_timestamp desc';

/** Newest first, by protobuf creation timestamp seconds; nanos are ignored. */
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

/**
 * Builds one CEL filter string for the public Notifications List RPC, or
 * undefined when no criteria are given (the server default filter applies).
 */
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

/** Own rows only. List also shows master announcements to managing admins;
 * the inbox and the badge both apply this guard so they agree. */
export const myRowsListFilter = (username: string): CelFilter<Notification> | undefined =>
  cel<Notification>((filter) => filter.field('spec.recipientId').equals(username));

/** Pins mark-all-as-read to the caller's own unread rows; sharing this one filter with the
 * count query keeps the dialog count and the bulk update in agreement. */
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
  // The recipient and state clauses are always present, so the expression is
  // never empty; cel() returns undefined only for an empty expression.
  if (filter === undefined) {
    throw new Error(`markAllAsReadFilter: the predicate for ${username} is unexpectedly empty`);
  }
  return filter;
};

/** Matches deliveries for one subscription. `spec.subscription.id` is a message chain, and cel() types it. */
export const subscriptionDeliveriesFilter = (
  subscriptionId: string,
): CelFilter<NotificationSubscriptionDelivery> | undefined =>
  cel<NotificationSubscriptionDelivery>((filter) =>
    filter.field('spec.subscription.id').equals(subscriptionId),
  );

/** Matches notifications whose severity is one of the given values (used by the subscription wizard). */
export const severityInFilter = (
  severities: readonly NotificationSeverity[],
): CelFilter<Notification> | undefined =>
  cel<Notification>((filter) => filter.field('spec.severity').isIn(severities));

/**
 * The object flows a subscription filter can address, by the case name of the
 * `spec.object` oneof arm that carries them. Derived from the generated
 * Notification type, so an arm the oneof does not carry is a compile error.
 */
export type SubscriptionResourceType = Extract<
  CelObjectRefArm<Notification, 'spec.object'>,
  'computeInstance' | 'bareMetalInstance' | 'cluster'
>;

/**
 * The structured match form of a subscription: the source of truth the wizard
 * edits, the compose helper serializes, and the summary derives from. The
 * union on `mode` makes a missing mode field a compile error.
 */
export type SubscriptionMatch =
  | {
      mode: 'category';
      /** The flow whose every object matches. */
      category: SubscriptionResourceType;
      severities: readonly NotificationSeverity[];
    }
  | {
      mode: 'resource';
      /** The type of the one object that matches. */
      resourceType: SubscriptionResourceType;
      resourceId: string;
      severities: readonly NotificationSeverity[];
    }
  | {
      mode: 'custom';
      expression: string;
    };

/**
 * Unwraps a composed filter whose first clause is static: the builder always
 * yields a predicate, so an empty result is a programmer error that fails
 * loudly here instead of growing the shared cel module.
 */
const requiredFilter = (filter: CelFilter<Notification> | undefined): CelFilter<Notification> => {
  if (filter === undefined) {
    throw new Error('the composed filter is empty but its first clause is static');
  }
  return filter;
};

/**
 * Composes the CEL filter the server stores on a subscription from the
 * structured match form. Category mode matches every object of the flow,
 * resource mode one object id, and custom mode the expression verbatim; the
 * typed builders guarantee the grammar, and an empty severity list means every
 * severity (the clause is dropped).
 */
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

/**
 * List filter for the Announcements tab: master announcement rows only (empty
 * recipient id). An optional scope pins platform or tenant masters.
 */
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
    // No external-IP details route exists yet; the list page is the only navigable destination, so the id is unused.
    case 'externalIp':
      return '/networking/external-ips';
    default:
      return undefined;
  }
};
