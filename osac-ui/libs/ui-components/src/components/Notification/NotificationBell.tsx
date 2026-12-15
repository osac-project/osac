import { useState } from 'react';
import { Badge, Button } from '@patternfly/react-core';
import BellIcon from '@patternfly/react-icons/dist/esm/icons/bell-icon';

import { Notifications } from '@osac/types';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { UNREAD_INBOX_FILTER } from '@osac/ui-components/api/v1/notifications';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import NotificationCenter from './NotificationCenter';

import './NotificationBell.css';

const NotificationBell = () => {
  const { t } = useTranslation();
  const [isOpen, setIsOpen] = useState(false);
  const { data } = useListResource(
    Notifications,
    { filter: UNREAD_INBOX_FILTER, limit: 1 },
    { refetchInterval: 30_000 },
  );

  const unread = data?.total ?? 0;

  return (
    <>
      <span className="notification-bell">
        <Button
          variant="plain"
          icon={<BellIcon />}
          aria-label={
            unread > 0
              ? t('Notifications, {{count}} unread', { count: unread })
              : t('Notifications')
          }
          aria-expanded={isOpen}
          onClick={() => setIsOpen((current) => !current)}
        />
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
