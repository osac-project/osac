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
import { severityStatus } from '@osac/ui-components/components/Notification/inbox/severity';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import DeleteAllDialog from './DeleteAllDialog';
import MarkAllAsReadDialog from './inbox/MarkAllAsReadDialog';
import { useDeleteAll } from './useDeleteAll';
import { useMarkAllAsRead } from './inbox/useMarkAllAsRead';
import { useNotificationRowActions } from './inbox/useNotificationRowActions';

const SECTION_LIMIT = 10;

/** The header kebab's key in the drawer's open-menu state; rows use their notification id. */
const HEADER_MENU = 'header';

/** Which drawer section a severity belongs to; a new severity is a compile error. */
type NotificationSection = 'critical' | 'other';
const SEVERITY_SECTION: Record<NotificationSeverity, NotificationSection> = {
  [NotificationSeverity.UNSPECIFIED]: 'other',
  [NotificationSeverity.INFO]: 'other',
  [NotificationSeverity.WARNING]: 'other',
  [NotificationSeverity.CRITICAL]: 'critical',
};
// Every severity the enum declares, so no section can silently omit one.
const ALL_SEVERITIES = Object.values(NotificationSeverity).filter(
  (severity): severity is NotificationSeverity => typeof severity === 'number',
);
const sectionSeverities = (section: NotificationSection): NotificationSeverity[] =>
  ALL_SEVERITIES.filter((severity) => SEVERITY_SECTION[severity] === section);

interface NotificationDrawerItemProps {
  notification: Notification;
  onClose: () => void;
  onViewDetails: () => void;
  /** Whether this row's kebab menu is open; the drawer owns the state. */
  isMenuOpen: boolean;
  onMenuOpenChange: (open: boolean) => void;
}

/** One drawer row: the shared row-actions owner behind its kebab menu. */
const NotificationDrawerItem = ({
  notification,
  onClose,
  onViewDetails,
  isMenuOpen,
  onMenuOpenChange,
}: NotificationDrawerItemProps) => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { canDelete, canMarkRead, canMarkUnread, markState, requestDelete, deleteModal } =
    useNotificationRowActions(notification);
  const spec = notification.spec;
  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
  // The shared severity status is the drawer variant; the platform palette
  // owns the color, no local mapping.
  const variant = severityStatus[severity];
  const isUnread = spec?.state === NotificationState.UNREAD;
  const resourcePath = notificationResourcePath(spec?.object);
  const actions: Action[] = [{ label: t('View details'), onClick: onViewDetails }];
  if (canMarkRead) {
    actions.push({
      label: t('Mark as read'),
      onClick: () => markState(NotificationState.READ),
    });
  }
  if (canMarkUnread) {
    actions.push({
      label: t('Mark as unread'),
      onClick: () => markState(NotificationState.UNREAD),
    });
  }
  if (canDelete) {
    actions.push({ label: t('Delete'), onClick: requestDelete });
  }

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
          {/* Clicks on the kebab belong to the actions menu, not to the row
              that opens the detail page. Keydowns are not stopped: they must
              reach PatternFly's window listeners so Escape closes the menu,
              and the drawer's own handler, which closes menus first. */}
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
  /** True while the shell's notification drawer is expanded; Escape closes only then. */
  open: boolean;
}

/**
 * The masthead notification drawer. It lists exactly what the inbox lists —
 * the caller's own rows, announcement copies included; masters never appear —
 * and read, delete, and mark-all behave the same on both surfaces because
 * they run through the same shared owners.
 */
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
  // The one kebab menu that may be open: the header's or one row's. Owning
  // the state here keeps a second menu from stacking on a first and lets
  // Escape close the menu before the drawer.
  const [openMenu, setOpenMenu] = useState<string>();
  const setMenuOpen = (menu: string, isOpen: boolean) => setOpenMenu(isOpen ? menu : undefined);

  // The recipient guard the inbox uses: the drawer's rows are the caller's
  // rows, never the master announcements managing admins can also list.
  const myRows = myRowsListFilter(username);
  // "Mark all as read" is an operation, not a view: the sanctioned builder
  // pins it to the caller's own unread rows, so the confirm dialog's count
  // and the bulk update agree with the badge beside them.
  const markAllFilter = markAllAsReadFilter(username, {});
  const criticalFilter: CelFilter<Notification> | undefined = cel<Notification>((builder) =>
    builder.and(myRows, notificationsListFilter({ severity: sectionSeverities('critical') })),
  );
  const otherFilter: CelFilter<Notification> | undefined = cel<Notification>((builder) =>
    builder.and(myRows, notificationsListFilter({ severity: sectionSeverities('other') })),
  );
  // The drawer's queries poll at the global default like the badge beside
  // them: no `enabled: open` gating, so the list is fresh whenever the drawer
  // opens and the two surfaces can never disagree on staleness.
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
  // The bulk delete fires the same delete RPC as the row Delete, so it
  // carries the same SelfSubjectAccessReview gate — hidden when denied,
  // exactly like the row action.
  const { allowed: canDeleteAll } = usePermissions(Notifications, 'delete');

  const critical = criticalQuery.data?.items ?? [];
  const other = otherQuery.data?.items ?? [];
  const criticalTotal = criticalQuery.data?.total ?? 0;
  const otherTotal = otherQuery.data?.total ?? 0;
  const total = criticalTotal + otherTotal;

  useEffect(() => {
    if (!open) {
      // A collapsed drawer never reopens with a menu still marked open.
      setOpenMenu(undefined);
      return undefined;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      // Escape belongs to an open modal dialog (delete, mark-all, or
      // delete-all); PatternFly closes that one itself.
      if (document.querySelector('[role="dialog"]')) {
        return;
      }
      // Escape closes an open kebab menu first; the drawer is next.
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
  // Keep the cached list visible when a background poll fails; the bell badge
  // already signals the unavailable state. Only take the body over with the
  // error panel when there is nothing cached to show.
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
                      {/* PatternFly's CSS never hides group children, so the
                          list is rendered only while the group is expanded —
                          collapsing must actually collapse. */}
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
