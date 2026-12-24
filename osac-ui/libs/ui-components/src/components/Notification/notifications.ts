import {
  type Notification,
  NotificationKind,
  type NotificationObjectReference,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationSubscriptionDelivery,
} from '@osac/types';
import type { UserRole } from '@osac/ui-components/shellTypes';

import { type CelBuilder, type CelFilter, celRequired } from '../../api/cel';

/**
 * Route for a role's notification inbox. Roles without an inbox route must not
 * see the masthead bell or a drawer that links nowhere.
 */
export const notificationsPathForRole = (role: UserRole | undefined): string | undefined => {
  if (role === 'admin') {
    return '/admin/notifications';
  }
  if (role === 'tenant-admin' || role === 'tenant-user') {
    return '/notifications';
  }
  return undefined;
};

export const ANNOUNCEMENT_TYPE_BROADCAST = 'osac.notification.announcement.broadcast';

/** Newest-first ordering supported by the notifications List RPC. */
export const NEWEST_FIRST_ORDER = 'metadata.creation_timestamp desc';

/**
 * Event-driven notification kinds. The inbox query no longer restricts kinds
 * (announcement copies arrive as normal rows); these gate dismiss rules only.
 */
export const INBOX_NOTIFICATION_KINDS = [
  NotificationKind.EVENT,
  NotificationKind.QUOTA,
  NotificationKind.METER,
  NotificationKind.BILLING,
] as const;

/** PatternFly NotificationDrawerListItem variant per severity; UNSPECIFIED renders as custom. */
export const severityDrawerVariant: Record<
  NotificationSeverity,
  'danger' | 'warning' | 'info' | 'custom'
> = {
  [NotificationSeverity.UNSPECIFIED]: 'custom',
  [NotificationSeverity.INFO]: 'info',
  [NotificationSeverity.WARNING]: 'warning',
  [NotificationSeverity.CRITICAL]: 'danger',
};

/** True for the event-driven kinds that appear in a user's inbox. */
export const isInboxKind = (kind: NotificationKind | undefined): boolean =>
  kind !== undefined && (INBOX_NOTIFICATION_KINDS as readonly NotificationKind[]).includes(kind);

/** Which role may dismiss an announcement of the given scope. */
export const canDismissAnnouncement = (
  role: UserRole | undefined,
  scope: NotificationScope | undefined,
): boolean => {
  if (scope === NotificationScope.PLATFORM) {
    return role === 'admin';
  }
  if (scope === NotificationScope.TENANT) {
    return role === 'tenant-admin';
  }
  return false;
};

/**
 * Inbox items may be dismissed by their reader, and so may a per-user
 * announcement copy: it is an ordinary personal row, so its owner dismisses
 * it whatever the scope. Masters keep the scope role rules.
 */
export const canDismiss = (notification: Notification, role: UserRole): boolean => {
  if (isInboxKind(notification.spec?.kind) || notification.spec?.recipientId !== '') {
    return true;
  }
  return canDismissAnnouncement(role, notification.spec?.scope);
};

/** True for the master announcement row: the audience-wide management record with no recipient. */
export const isMasterAnnouncement = (notification: Notification): boolean =>
  notification.spec?.kind === NotificationKind.ANNOUNCEMENT && !notification.spec?.recipientId;

/**
 * CEL clause matching rows that are content for the caller. Master
 * announcements are management records; the server still returns them to
 * platform and tenant admins, so every "my rows" surface excludes them
 * explicitly by recipient id (absent reads as the empty string).
 */
export const ownRowClause = (filter: CelBuilder<Notification>): CelFilter<Notification> =>
  filter.or(
    filter.field('spec.kind').notEquals(NotificationKind.ANNOUNCEMENT),
    filter.field('spec.recipientId').notEquals(''),
  );

type NotificationsListFilterCriteria = {
  kinds?: NotificationKind[];
  scope?: NotificationScope;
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
    criteria.kinds?.length ||
    criteria.scope !== undefined ||
    criteria.severity?.length ||
    criteria.state?.length ||
    search,
  );

  if (!hasCriteria) {
    return undefined;
  }

  return celRequired<Notification>((filter) => {
    const clauses: CelFilter<Notification>[] = [];

    if (criteria.kinds?.length) {
      clauses.push(filter.field('spec.kind').isIn(criteria.kinds));
    }
    if (criteria.scope !== undefined) {
      clauses.push(filter.field('spec.scope').equals(criteria.scope));
    }
    if (criteria.severity?.length) {
      clauses.push(filter.field('spec.severity').isIn(criteria.severity));
    }
    if (criteria.state?.length) {
      clauses.push(filter.field('spec.state').isIn(criteria.state));
    }
    if (search) {
      clauses.push(filter.field('spec.title').contains(search));
    }
    return filter.and(...clauses);
  });
};

/**
 * List filter for the "my rows" surfaces (inbox page and bell drawer): the
 * caller's own rows, master announcements excluded, plus the usual criteria.
 * Both surfaces use this, so their content stays identical by construction.
 */
export const myRowsListFilter = (
  criteria: NotificationsListFilterCriteria,
): CelFilter<Notification> =>
  celRequired<Notification>((filter) =>
    filter.and(ownRowClause(filter), notificationsListFilter(criteria)),
  );

/**
 * List filter for the Broadcasts tab: master announcement rows only (empty
 * recipient id). An optional scope pins platform or tenant masters.
 */
export const masterAnnouncementsFilter = (scope?: NotificationScope): CelFilter<Notification> =>
  celRequired<Notification>((filter) =>
    filter.and(
      filter.field('spec.kind').equals(NotificationKind.ANNOUNCEMENT),
      filter.field('spec.recipientId').equals(''),
      scope === undefined ? undefined : filter.field('spec.scope').equals(scope),
    ),
  );

/** Every unread row for the signed-in user: announcement copies in, masters out. */
export const UNREAD_INBOX_FILTER: CelFilter<Notification> = celRequired<Notification>((filter) =>
  filter.and(ownRowClause(filter), filter.field('spec.state').equals(NotificationState.UNREAD)),
);

/** Matches deliveries for one subscription. `spec.subscription.id` is a message chain, and cel() types it. */
export const subscriptionDeliveriesFilter = (
  subscriptionId: string,
): CelFilter<NotificationSubscriptionDelivery> =>
  celRequired<NotificationSubscriptionDelivery>((filter) =>
    filter.field('spec.subscription.id').equals(subscriptionId),
  );

/** Matches notifications whose severity is one of the given values (used by the subscription wizard). */
export const severityInFilter = (
  severities: readonly NotificationSeverity[],
): CelFilter<Notification> =>
  celRequired<Notification>((filter) => filter.field('spec.severity').isIn(severities));

export const kindInFilter = (kinds: readonly NotificationKind[]): CelFilter<Notification> =>
  celRequired<Notification>((filter) => filter.field('spec.kind').isIn(kinds));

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
