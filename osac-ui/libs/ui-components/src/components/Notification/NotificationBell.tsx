import { NotificationBadge, Tooltip } from '@patternfly/react-core';

import { Notifications } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { markAllAsReadFilter } from '@osac/ui-components/components/Notification/notifications';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

interface NotificationBellProps {
  isExpanded: boolean;
  onToggle: () => void;
}

/**
 * The masthead unread badge. It counts exactly what the drawer lists — the
 * caller's own unread rows, announcement copies included — so the two can
 * never disagree. The shell only mounts it for callers that have the
 * /notifications route.
 */
const NotificationBell = ({ isExpanded, onToggle }: NotificationBellProps) => {
  const { t } = useTranslation();
  const { username } = useSession();
  // The badge counts the caller's own unread rows — the same predicate the
  // mark-all operation acts on, so the count and the operation can never
  // disagree.
  const filter = markAllAsReadFilter(username, {});
  const { data, error } = useListResource(Notifications, { filter, limit: 1 });

  // keepPreviousData means a failed refetch keeps the last known count; only
  // mask a total failure (nothing cached yet) with no badge at all.
  const unread = data?.total ?? 0;
  let label: string;
  if (error) {
    label = t('Notifications, unavailable');
  } else if (unread > 0) {
    label = t('Notifications, {{unread}} unread', { unread });
  } else {
    label = t('Notifications');
  }
  const badge = (
    <NotificationBadge
      aria-label={label}
      variant={unread > 0 ? 'unread' : 'read'}
      count={unread > 99 ? 0 : unread}
      isExpanded={isExpanded}
      onClick={onToggle}
    >
      {unread > 99 ? '99+' : undefined}
    </NotificationBadge>
  );

  return error ? (
    <Tooltip content={t('Notifications are unavailable right now.')}>{badge}</Tooltip>
  ) : (
    badge
  );
};

export default NotificationBell;
