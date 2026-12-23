import { NotificationBadge, Tooltip } from '@patternfly/react-core';

import { Notifications } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import {
  UNREAD_INBOX_FILTER,
  notificationsPathForRole,
} from '@osac/ui-components/components/Notification/notifications';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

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
    },
  );

  if (!notificationsPath) {
    return null;
  }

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
      {unread > 99 ? t('99+') : undefined}
    </NotificationBadge>
  );

  return error ? (
    <Tooltip content={t('Notifications are unavailable right now.')}>{badge}</Tooltip>
  ) : (
    badge
  );
};

export default NotificationBell;
