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

/** Unread badge in the masthead. Counts the same rows the drawer lists. */
const NotificationBell = ({ isExpanded, onToggle }: NotificationBellProps) => {
  const { t } = useTranslation();
  const { username } = useSession();
  const filter = markAllAsReadFilter(username, {});
  const { data, error } = useListResource(Notifications, { filter, limit: 1 });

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
