import { type MessageInitShape } from '@bufbuild/protobuf';
import type { UseQueryOptions } from '@tanstack/react-query';

import {
  type Notification,
  NotificationKind,
  type NotificationObjectReference,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  type NotificationSubscriptionDelivery,
  Notifications,
  type NotificationsGetResponse,
  NotificationsListRequestSchema,
  type NotificationsListResponse,
  NotificationsUpdateRequestSchema,
} from '@osac/types';

import { type CelFilter, cel } from '../../api/cel';
import {
  useCreateResource,
  useDeleteResource,
  useGetResource,
  useListResource,
  useUpdateResource,
} from '../../api/use-resource';
import type { UserRole } from '../../shellTypes';
import { EXTERNAL_IPS_LIST_PATH } from '../ExternalIp/CreatePage/values';
import { SUBNETS_LIST_PATH, virtualNetworkDetailsPath } from '../networking/subnet-list-utils';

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

/** Kinds that appear in a user's inbox. Announcements are banners, not inbox rows. */
export const INBOX_NOTIFICATION_KINDS = [
  NotificationKind.EVENT,
  NotificationKind.QUOTA,
  NotificationKind.METER,
  NotificationKind.BILLING,
] as const;

/** True for the event-driven kinds that appear in a user's inbox. */
export const isInboxKind = (kind: NotificationKind | undefined): boolean =>
  kind !== undefined && (INBOX_NOTIFICATION_KINDS as readonly NotificationKind[]).includes(kind);

export const isInboxNotification = (notification: Pick<Notification, 'spec'>): boolean =>
  isInboxKind(notification.spec?.kind);

type NotificationsListFilterCriteria = {
  kind?: NotificationKind;
  scope?: NotificationScope;
  severity?: NotificationSeverity[];
  state?: NotificationState[];
  search?: string;
  tenant?: string;
};

type NotificationsListOptions = Omit<
  UseQueryOptions<NotificationsListResponse, unknown, NotificationsListResponse>,
  'queryFn' | 'queryKey' | 'select' | 'placeholderData'
>;

type NotificationOptions = Omit<
  UseQueryOptions<NotificationsGetResponse, unknown, NotificationsGetResponse>,
  'queryFn' | 'queryKey' | 'select' | 'placeholderData'
>;

export type NotificationStateUpdate = {
  id: string;
  state: NotificationState;
};

/** Builds a state-only update. The server rejects changes to other spec fields. */
export const notificationStateUpdate = ({
  id,
  state,
}: NotificationStateUpdate): MessageInitShape<typeof NotificationsUpdateRequestSchema> => ({
  object: { id, spec: { state } },
  updateMask: { paths: ['spec.state'] },
});

/**
 * Lists notifications with server-side newest-first ordering. Callers can
 * override the order, filter, or page through the request.
 */
export const useNotificationsList = (
  request: MessageInitShape<typeof NotificationsListRequestSchema> = {},
  options: NotificationsListOptions = {},
) => useListResource(Notifications, { order: NEWEST_FIRST_ORDER, ...request }, options);

export const useNotification = (id: string, options: NotificationOptions = {}) =>
  useGetResource(Notifications, { id }, { enabled: Boolean(id), ...options });

export const useCreateNotification = () => useCreateResource(Notifications);

export const useUpdateNotification = () => useUpdateResource(Notifications);

export const useDeleteNotification = () => useDeleteResource(Notifications);

/** Updates only `spec.state`, which is the sole mutable inbox field. */
export const useUpdateNotificationState = () => {
  const mutation = useUpdateResource(Notifications);
  return {
    ...mutation,
    mutate: (update: NotificationStateUpdate, options?: Parameters<typeof mutation.mutate>[1]) =>
      mutation.mutate(notificationStateUpdate(update), options),
    mutateAsync: (
      update: NotificationStateUpdate,
      options?: Parameters<typeof mutation.mutateAsync>[1],
    ) => mutation.mutateAsync(notificationStateUpdate(update), options),
  };
};

/**
 * Builds one CEL filter string for the public Notifications List RPC, or
 * undefined when no criteria are given (the server default filter applies).
 */
export const notificationsListFilter = (
  criteria: NotificationsListFilterCriteria,
): string | undefined => {
  const search = criteria.search?.trim();
  const hasCriteria = Boolean(
    criteria.kind !== undefined ||
    criteria.scope !== undefined ||
    criteria.severity?.length ||
    criteria.state?.length ||
    criteria.tenant ||
    search,
  );

  if (!hasCriteria) {
    return undefined;
  }

  return cel<Notification>((filter) => {
    const clauses: CelFilter<Notification>[] = [];

    if (criteria.kind !== undefined) {
      clauses.push(filter.field('spec.kind').equals(criteria.kind));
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
    if (criteria.tenant) {
      clauses.push(filter.field('metadata.tenant').equals(criteria.tenant));
    }

    return filter.and(...clauses);
  }) as CelFilter<Notification>;
};

// By construction the predicate below is always defined, so the cast is safe.
export const UNREAD_INBOX_FILTER: string = cel<Notification>((filter) =>
  filter.and(
    filter.field('spec.kind').isIn([...INBOX_NOTIFICATION_KINDS]),
    filter.field('spec.state').equals(NotificationState.UNREAD),
  ),
) as CelFilter<Notification>;

// By construction the predicate below is always defined, so the cast is safe.
export const ANNOUNCEMENT_LIST_FILTER: string = cel<Notification>((filter) =>
  filter.field('spec.kind').equals(NotificationKind.ANNOUNCEMENT),
) as CelFilter<Notification>;

/** Matches deliveries for one subscription. `spec.subscription.id` is a message chain, and cel() types it. */
export const subscriptionDeliveriesFilter = (subscriptionId: string): string =>
  cel<NotificationSubscriptionDelivery>((filter) =>
    filter.field('spec.subscription.id').equals(subscriptionId),
  ) as CelFilter<NotificationSubscriptionDelivery>;

/** Matches notifications whose severity is one of the given values (used by the subscription wizard). */
export const severityInFilter = (severities: readonly NotificationSeverity[]): string =>
  cel<Notification>((filter) =>
    filter.field('spec.severity').isIn(severities),
  ) as CelFilter<Notification>;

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
        ? `${SUBNETS_LIST_PATH}/${encodeURIComponent(object.value.id)}`
        : undefined;
    case 'virtualNetwork':
      return object.value.id ? virtualNetworkDetailsPath(object.value.id) : undefined;
    case 'externalIp':
      return EXTERNAL_IPS_LIST_PATH;
    default:
      return undefined;
  }
};
