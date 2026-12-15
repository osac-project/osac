import { useState } from 'react';
import { Badge, Button, Tooltip } from '@patternfly/react-core';
import BellIcon from '@patternfly/react-icons/dist/esm/icons/bell-icon';

import { Notifications } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { UNREAD_INBOX_FILTER } from '@osac/ui-components/api/v1/notifications';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import NotificationCenter from './NotificationCenter';

import './NotificationBell.css';

// The bell renders on every page; poll it at a third of the app default
// (10s) to keep masthead traffic proportional to its value.
const NOTIFICATIONS_BADGE_POLL_INTERVAL = 30_000;

const NotificationBell = () => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const { data, error } = useListResource(
    Notifications,
    { filter: UNREAD_INBOX_FILTER, limit: 1 },
    { refetchInterval: NOTIFICATIONS_BADGE_POLL_INTERVAL },
  );

  // keepPreviousData means a failed refetch keeps the last known count; only
  // mask a total failure (nothing cached yet) with no badge at all.
  const unread = data?.total ?? 0;

  const bell = (
    <Button
      variant="plain"
      icon={<BellIcon />}
      aria-label={
        error
          ? t('Notifications, unavailable')
          : unread > 0
            ? t('Notifications, {{count}} unread', { count: unread })
            : t('Notifications')
      }
      aria-expanded={isOpen}
      onClick={() => setIsOpen((current) => !current)}
    />
  );

  return (
    <>
      <span className="notification-bell">
        {error ? (
          <Tooltip content={t('Notifications are unavailable right now.')}>{bell}</Tooltip>
        ) : (
          bell
        )}
        {unread > 0 ? (
          <Badge className="notification-bell__badge" aria-hidden="true">
            {unread > 99 ? '99+' : unread}
          </Badge>
        ) : null}
      </span>
      {isOpen ? <NotificationCenter onClose={() => setIsOpen(false)} /> : null}
    </>
  );
};

export default NotificationBell;
