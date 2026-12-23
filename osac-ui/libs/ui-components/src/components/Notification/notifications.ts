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

import { type CelFilter, celRequired } from '../../api/cel';

/**
 * Route for a role's notification inbox. Roles without an inbox route must not
 * see the masthead bell or a drawer that links nowhere.
 */
export const notificationsPathForRole = (role: UserRole | undefined): string | undefined => {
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

/** Inbox items may be dismissed by their reader; announcements follow the scope role rules. */
export const canDismiss = (notification: Notification, role: UserRole): boolean => {
  if (isInboxKind(notification.spec?.kind)) {
    return true;
  }
  return canDismissAnnouncement(role, notification.spec?.scope);
};

type NotificationsListFilterCriteria = {
  kind?: NotificationKind;
  severity?: NotificationSeverity[];
  state?: NotificationState[];
  search?: string;
};

/** Inbox list filter: only kinds that appear in a user's inbox (announcements are banners). */
export const inboxListFilter = (
  criteria: NotificationsListFilterCriteria,
): CelFilter<Notification> =>
  celRequired<Notification>((filter) =>
    filter.and(
      filter.field('spec.kind').isIn([...INBOX_NOTIFICATION_KINDS]),
      notificationsListFilter(criteria),
    ),
  );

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

  return celRequired<Notification>((filter) => {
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
      clauses.push(filter.field('spec.title').contains(search));
    }

    return filter.and(...clauses);
  });
};

/** Every unread row for the signed-in user, announcement copies included. */
export const UNREAD_INBOX_FILTER: CelFilter<Notification> = celRequired<Notification>((filter) =>
  filter.field('spec.state').equals(NotificationState.UNREAD),
);

export const ANNOUNCEMENT_LIST_FILTER: CelFilter<Notification> = celRequired<Notification>(
  (filter) => filter.field('spec.kind').equals(NotificationKind.ANNOUNCEMENT),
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

// Oneof case names as generated by protobuf-es (camelCase).
export const notificationResourcePath = (
  ref: NotificationObjectReference | undefined,
): string | undefined => {
  const object = ref?.object;
  switch (object?.case) {
    case 'cluster':
      return object.value.id ? `/clusters/${encodeURIComponent(object.value.id)}` : undefined;
    case 'computeInstance':
      return object.value.id ? `/vms/${encodeURIComponent(object.value.id)}` : undefined;
    case 'bareMetalInstance':
      return object.value.id ? `/bare-metal/${encodeURIComponent(object.value.id)}` : undefined;
    case 'subnet':
      return object.value.id
        ? `/networking/subnets/${encodeURIComponent(object.value.id)}`
        : undefined;
    case 'virtualNetwork':
      return object.value.id
        ? `/networking/virtual-networks/${encodeURIComponent(object.value.id)}`
        : undefined;
    // No external-IP details route exists yet; the list page is the only navigable destination, so the id is unused.
    case 'externalIp':
      return '/networking/external-ips';
    default:
      return undefined;
  }
};
