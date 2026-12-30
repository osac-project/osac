import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  NotificationDrawer,
  NotificationDrawerBody,
  NotificationDrawerGroup,
  NotificationDrawerGroupList,
  NotificationDrawerHeader,
  NotificationDrawerList,
  NotificationDrawerListItem,
  NotificationDrawerListItemBody,
  NotificationDrawerListItemHeader,
} from '@patternfly/react-core';
import InboxIcon from '@patternfly/react-icons/dist/esm/icons/inbox-icon';

import {
  type Notification,
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import { type CelFilter, cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import {
  NEWEST_FIRST_ORDER,
  markAllAsReadFilter,
  myRowsListFilter,
  notificationResourcePath,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import { severityStatus } from '@osac/ui-components/components/Notification/inbox/SeverityLabel';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import DeleteAllDialog from './DeleteAllDialog';
import MarkAllAsReadDialog, { useMarkAllAsRead } from './inbox/MarkAllAsReadDialog';
import { useDeleteAll } from './useDeleteAll';
import { useNotificationRowActions } from './inbox/useNotificationRowActions';

const SECTION_LIMIT = 10;

const HEADER_MENU = 'header';

type NotificationSection = 'critical' | 'other';
const SEVERITY_SECTION: Record<NotificationSeverity, NotificationSection> = {
  [NotificationSeverity.UNSPECIFIED]: 'other',
  [NotificationSeverity.INFO]: 'other',
  [NotificationSeverity.WARNING]: 'other',
  [NotificationSeverity.CRITICAL]: 'critical',
};
const ALL_SEVERITIES = Object.values(NotificationSeverity).filter(
  (severity): severity is NotificationSeverity => typeof severity === 'number',
);
const sectionSeverities = (section: NotificationSection): NotificationSeverity[] =>
  ALL_SEVERITIES.filter((severity) => SEVERITY_SECTION[severity] === section);

interface NotificationDrawerItemProps {
  notification: Notification;
  onClose: () => void;
  onViewDetails: () => void;
  isMenuOpen: boolean;
  onMenuOpenChange: (open: boolean) => void;
}

const NotificationDrawerItem = ({
  notification,
  onClose,
  onViewDetails,
  isMenuOpen,
  onMenuOpenChange,
}: NotificationDrawerItemProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { actions, deleteModal } = useNotificationRowActions(notification, { onViewDetails });
  const spec = notification.spec;
  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
  const variant = severityStatus[severity];
  const isUnread = spec?.state === NotificationState.UNREAD;
  const resourcePath = notificationResourcePath(spec?.object);

  return (
    <>
      <NotificationDrawerListItem
        variant={variant}
        isRead={!isUnread}
        readStateScreenReaderText={isUnread ? t('Unread') : t('Read')}
        onClick={onViewDetails}
      >
        <NotificationDrawerListItemHeader
          title={spec?.title ?? ''}
          truncateTitle={1}
          variant={variant}
        >
          {/* Kebab clicks belong to the menu, not the row. */}
          <div role="presentation" onClick={(event) => event.stopPropagation()}>
            <ActionsMenu
              ariaLabel={t('Actions for {{name}}', { name: spec?.title })}
              actions={actions}
              isOpen={isMenuOpen}
              onOpenChange={onMenuOpenChange}
            />
          </div>
        </NotificationDrawerListItemHeader>
        <NotificationDrawerListItemBody
          timestamp={<Timestamp value={notification.metadata?.creationTimestamp} />}
        >
          {resourcePath ? (
            <Button
              variant="link"
              isInline
              onClick={(event) => {
                event.stopPropagation();
                onClose();
                navigate(resourcePath);
              }}
            >
              {t('Open')}
            </Button>
          ) : null}
        </NotificationDrawerListItemBody>
      </NotificationDrawerListItem>
      {deleteModal}
    </>
  );
};

interface NotificationCenterProps {
  onClose: () => void;
  open: boolean;
}

/** The masthead notification drawer. Shows the caller's own rows, the same rows as the inbox. */
const NotificationCenter = ({ onClose, open }: NotificationCenterProps) => {
  const { t } = useTranslation();
  const { username } = useSession();
  const navigate = useNavigate();
  const openNotification = (notification: Notification) => {
    onClose();
    navigate(`/notifications/${notification.id}`);
  };
  const [criticalExpanded, setCriticalExpanded] = useState(true);
  const [otherExpanded, setOtherExpanded] = useState(true);
  // One open kebab at a time, so Escape closes the menu before the drawer.
  const [openMenu, setOpenMenu] = useState<string>();
  const setMenuOpen = (menu: string, isOpen: boolean) => setOpenMenu(isOpen ? menu : undefined);

  const myRows = myRowsListFilter(username);
  const markAllFilter = markAllAsReadFilter(username, {});
  const criticalFilter: CelFilter<Notification> | undefined = cel<Notification>((builder) =>
    builder.and(myRows, notificationsListFilter({ severity: sectionSeverities('critical') })),
  );
  const otherFilter: CelFilter<Notification> | undefined = cel<Notification>((builder) =>
    builder.and(myRows, notificationsListFilter({ severity: sectionSeverities('other') })),
  );
  const criticalQuery = useListResource(Notifications, {
    filter: criticalFilter,
    order: NEWEST_FIRST_ORDER,
    limit: SECTION_LIMIT,
  });
  const otherQuery = useListResource(Notifications, {
    filter: otherFilter,
    order: NEWEST_FIRST_ORDER,
    limit: SECTION_LIMIT,
  });
  const {
    unreadCount,
    isOpen: markAllOpen,
    isPending: markAllPending,
    error: markAllError,
    open: openMarkAll,
    close: closeMarkAll,
    confirm: markAllAsRead,
  } = useMarkAllAsRead(markAllFilter);
  const {
    deletableCount,
    isOpen: deleteAllOpen,
    isPending: deleteAllPending,
    error: deleteAllError,
    open: openDeleteAll,
    close: closeDeleteAll,
    confirm: deleteAll,
  } = useDeleteAll(myRows);
  const { allowed: canDeleteAll } = usePermissions(Notifications, 'delete');

  const critical = criticalQuery.data?.items ?? [];
  const other = otherQuery.data?.items ?? [];
  const criticalTotal = criticalQuery.data?.total ?? 0;
  const otherTotal = otherQuery.data?.total ?? 0;
  const total = criticalTotal + otherTotal;

  useEffect(() => {
    if (!open) {
      setOpenMenu(undefined);
      return undefined;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      if (document.querySelector('[role="dialog"]')) {
        return;
      }
      if (openMenu !== undefined) {
        setOpenMenu(undefined);
        return;
      }
      onClose();
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [onClose, open, openMenu]);

  const viewAll = () => {
    onClose();
    navigate('/notifications');
  };

  const isLoading =
    criticalQuery.isLoading ||
    otherQuery.isLoading ||
    criticalQuery.isPlaceholderData ||
    otherQuery.isPlaceholderData;
  const hasCachedData = Boolean(criticalQuery.data || otherQuery.data);
  const error = hasCachedData ? undefined : (criticalQuery.error ?? otherQuery.error);

  const kebabActions: Action[] = [];
  if (unreadCount > 0) {
    kebabActions.push({
      label: t('Mark all as read'),
      onClick: openMarkAll,
    });
  }
  if (canDeleteAll && deletableCount > 0) {
    kebabActions.push({
      label: t('Delete all'),
      onClick: openDeleteAll,
    });
  }

  return (
    <>
      <NotificationDrawer>
        <NotificationDrawerHeader
          count={unreadCount}
          title={t('Notifications')}
          unreadText={t('Unread')}
          onClose={onClose}
          closeButtonAriaLabel={t('Close')}
        >
          <ActionsMenu
            ariaLabel={t('Notification actions')}
            actions={kebabActions}
            isOpen={openMenu === HEADER_MENU}
            onOpenChange={(isOpen) => setMenuOpen(HEADER_MENU, isOpen)}
          />
        </NotificationDrawerHeader>
        <NotificationDrawerBody>
          <ListPageBody isLoading={isLoading} error={error} mode="inline">
            {total === 0 ? (
              <EmptyState icon={InboxIcon} titleText={t('No notifications yet')} headingLevel="h3">
                <EmptyStateBody>{t('You are all caught up.')}</EmptyStateBody>
              </EmptyState>
            ) : (
              <>
                <NotificationDrawerGroupList>
                  {criticalTotal > 0 ? (
                    <NotificationDrawerGroup
                      title={t('Critical')}
                      count={criticalTotal}
                      isExpanded={criticalExpanded}
                      onExpand={(_event, expanded) => setCriticalExpanded(expanded)}
                      headingLevel="h2"
                    >
                      {criticalExpanded ? (
                        <NotificationDrawerList aria-label={t('Critical notifications')}>
                          {critical.map((notification) => (
                            <NotificationDrawerItem
                              key={notification.id}
                              notification={notification}
                              onClose={onClose}
                              onViewDetails={() => openNotification(notification)}
                              isMenuOpen={openMenu === notification.id}
                              onMenuOpenChange={(isOpen) => setMenuOpen(notification.id, isOpen)}
                            />
                          ))}
                        </NotificationDrawerList>
                      ) : null}
                    </NotificationDrawerGroup>
                  ) : null}
                  {otherTotal > 0 ? (
                    <NotificationDrawerGroup
                      title={t('Other notifications')}
                      count={otherTotal}
                      isExpanded={otherExpanded}
                      onExpand={(_event, expanded) => setOtherExpanded(expanded)}
                      headingLevel="h2"
                    >
                      {otherExpanded ? (
                        <NotificationDrawerList aria-label={t('Other notifications')}>
                          {other.map((notification) => (
                            <NotificationDrawerItem
                              key={notification.id}
                              notification={notification}
                              onClose={onClose}
                              onViewDetails={() => openNotification(notification)}
                              isMenuOpen={openMenu === notification.id}
                              onMenuOpenChange={(isOpen) => setMenuOpen(notification.id, isOpen)}
                            />
                          ))}
                        </NotificationDrawerList>
                      ) : null}
                    </NotificationDrawerGroup>
                  ) : null}
                </NotificationDrawerGroupList>
                <Flex justifyContent={{ default: 'justifyContentCenter' }}>
                  <Button variant="link" isInline onClick={viewAll}>
                    {t('View all notifications')}
                  </Button>
                </Flex>
              </>
            )}
          </ListPageBody>
        </NotificationDrawerBody>
      </NotificationDrawer>
      {markAllOpen ? (
        <MarkAllAsReadDialog
          unreadCount={unreadCount}
          isPending={markAllPending}
          error={markAllError}
          onConfirm={markAllAsRead}
          onClose={closeMarkAll}
        />
      ) : null}
      {deleteAllOpen ? (
        <DeleteAllDialog
          deletableCount={deletableCount}
          isPending={deleteAllPending}
          error={deleteAllError}
          onConfirm={deleteAll}
          onClose={closeDeleteAll}
        />
      ) : null}
    </>
  );
};

export default NotificationCenter;
