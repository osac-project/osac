import { NotificationBadge, Tooltip } from '@patternfly/react-core';

import { Notifications } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import {
  UNREAD_INBOX_FILTER,
  notificationsPathForRole,
} from '@osac/ui-components/components/Notification/notifications';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

// The bell renders on every page; poll it at three times the app default
// (10s) — one third the frequency — to keep masthead traffic proportional to its value.
const NOTIFICATIONS_BADGE_POLL_INTERVAL = 30_000;

interface NotificationBellProps {
  isExpanded: boolean;
  onToggle: () => void;
}

const NotificationBell = ({ isExpanded, onToggle }: NotificationBellProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const notificationsPath = notificationsPathForRole(role);
  const { data, error } = useListResource(
    Notifications,
    { filter: UNREAD_INBOX_FILTER, limit: 1 },
    {
      enabled: Boolean(notificationsPath),
      refetchInterval: NOTIFICATIONS_BADGE_POLL_INTERVAL,
    },
  );

  if (!notificationsPath) {
    return null;
  }

  // keepPreviousData means a failed refetch keeps the last known count; only
  // mask a total failure (nothing cached yet) with no badge at all.
  const unread = data?.total ?? 0;
  const label = error
    ? t('Notifications, unavailable')
    : unread > 0
      ? t('Notifications, {{unread}} unread', { unread })
      : t('Notifications');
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
