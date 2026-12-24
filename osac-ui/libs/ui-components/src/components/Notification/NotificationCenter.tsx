import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  Label,
  NotificationDrawer,
  NotificationDrawerBody,
  NotificationDrawerGroup,
  NotificationDrawerGroupList,
  NotificationDrawerHeader,
  NotificationDrawerList,
  NotificationDrawerListItem,
  NotificationDrawerListItemBody,
  NotificationDrawerListItemHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import InboxIcon from '@patternfly/react-icons/dist/esm/icons/inbox-icon';

import {
  type Notification,
  NotificationKind,
  NotificationScope,
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import { celRequired } from '@osac/ui-components/api/cel';
import {
  useDeleteResource,
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import {
  INBOX_NOTIFICATION_KINDS,
  NEWEST_FIRST_ORDER,
  canDismiss,
  notificationResourcePath,
  notificationsListFilter,
  notificationsPathForRole,
  severityDrawerVariant,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import ClearAllDialog from './ClearAllDialog';
import MarkAllAsReadDialog from './MarkAllAsReadDialog';
import NotificationDetailModal from './NotificationDetailModal';
import { timeAgo } from './timeAgo';
import { useMarkAllAsRead } from './useMarkAllAsRead';

const SECTION_LIMIT = 10;

interface NotificationCenterProps {
  onClose: () => void;
  /** The PF drawer always mounts its children; gate queries on actual visibility. */
  open: boolean;
}

const NotificationCenter = ({ onClose, open }: NotificationCenterProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const navigate = useNavigate();
  const [detailTarget, setDetailTarget] = useState<Notification>();
  const [dismissTarget, setDismissTarget] = useState<Notification>();
  const [clearAllOpen, setClearAllOpen] = useState(false);
  const [clearAllPending, setClearAllPending] = useState(false);
  const [clearAllError, setClearAllError] = useState<string>();
  const [criticalExpanded, setCriticalExpanded] = useState(true);
  const [otherExpanded, setOtherExpanded] = useState(true);
  const {
    unreadCount,
    isOpen: markAllOpen,
    isPending: markAllPending,
    error: markAllError,
    open: openMarkAll,
    close: closeMarkAll,
    confirm: markAllAsRead,
  } = useMarkAllAsRead();

  const criticalFilter = notificationsListFilter({
    severity: [NotificationSeverity.CRITICAL],
  });
  const otherFilter = notificationsListFilter({
    severity: [
      NotificationSeverity.UNSPECIFIED,
      NotificationSeverity.INFO,
      NotificationSeverity.WARNING,
    ],
  });
  const criticalQuery = useListResource(
    Notifications,
    {
      filter: criticalFilter,
      order: NEWEST_FIRST_ORDER,
      limit: SECTION_LIMIT,
    },
    { enabled: open },
  );
  const otherQuery = useListResource(
    Notifications,
    {
      filter: otherFilter,
      order: NEWEST_FIRST_ORDER,
      limit: SECTION_LIMIT,
    },
    { enabled: open },
  );
  // Bulk dismissal must only clear recipient-owned rows: inbox items and the
  // caller's own announcement copies. Master announcements (no recipient) are
  // shared records, so they are never part of clear-all; the role that owns
  // their scope dismisses them individually (the platform-admin broadcast
  // surface lands separately, #3209).
  const dismissFilter = useMemo(
    () =>
      celRequired<Notification>((filter) => {
        const inboxKinds = filter.field('spec.kind').isIn([...INBOX_NOTIFICATION_KINDS]);
        const scope = role === 'tenant-admin' ? NotificationScope.TENANT : undefined;
        if (scope === undefined) {
          return inboxKinds;
        }
        return filter.or(
          inboxKinds,
          filter.and(
            filter.field('spec.kind').equals(NotificationKind.ANNOUNCEMENT),
            filter.field('spec.recipientId').notEquals(''),
            filter.field('spec.scope').equals(scope),
          ),
        );
      }),
    [role],
  );
  const allVisibleQuery = useListAllResources(Notifications, dismissFilter, { enabled: false });
  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const critical = criticalQuery.data?.items ?? [];
  const other = otherQuery.data?.items ?? [];
  const criticalTotal = criticalQuery.data?.total ?? 0;
  const otherTotal = otherQuery.data?.total ?? 0;
  const total = criticalTotal + otherTotal;
  const allPath = notificationsPathForRole(role);
  const hasOpenOverlay =
    detailTarget !== undefined || dismissTarget !== undefined || markAllOpen || clearAllOpen;

  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !hasOpenOverlay) {
        onClose();
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [hasOpenOverlay, onClose, open]);

  const viewAll = () => {
    onClose();
    if (allPath) {
      navigate(allPath);
    }
  };

  const setNotificationState = async (
    notification: Notification,
    state: NotificationState,
  ): Promise<boolean> => {
    try {
      await updateResource.mutateAsync({
        object: { id: notification.id, spec: { state } },
      });
      return true;
    } catch (updateError: unknown) {
      addToast({
        title: t('Failed to update the notification'),
        variant: 'danger',
        description: getErrorMessage(updateError),
      });
      return false;
    }
  };

  const onItemClick = async (notification: Notification) => {
    const isUnread = notification.spec?.state === NotificationState.UNREAD;
    if (isUnread) {
      const updated = await setNotificationState(notification, NotificationState.READ);
      setDetailTarget(
        updated && notification.spec
          ? { ...notification, spec: { ...notification.spec, state: NotificationState.READ } }
          : notification,
      );
      return;
    }
    setDetailTarget(notification);
  };

  const keptAnnouncementsText = (kept: number) =>
    t('{{count}} announcement you cannot dismiss was kept.', { count: kept });

  const clearAll = async () => {
    setClearAllPending(true);
    setClearAllError(undefined);
    try {
      const result = await allVisibleQuery.refetch();
      if (result.error) {
        setClearAllError(getErrorMessage(result.error));
        return;
      }
      if (!result.data) {
        setClearAllError(t('Failed to load notifications'));
        return;
      }
      // The server filter already selects only dismissable rows.
      const items = result.data.items;
      const skipped = total - items.length;
      const results = await Promise.allSettled(
        items.map((notification) => deleteResource.mutateAsync({ id: notification.id })),
      );
      const failures = results.filter(
        (outcome): outcome is PromiseRejectedResult => outcome.status === 'rejected',
      );
      if (items.length === 0) {
        // Nothing to dismiss; close with an explicit outcome.
        addToast({ variant: 'info', title: t('Nothing to dismiss') });
        setClearAllOpen(false);
        return;
      }
      if (failures.length === 0) {
        addToast({
          variant: 'success',
          title: t('Dismissed {{count}} notifications', { count: items.length }),
          ...(skipped > 0 ? { description: keptAnnouncementsText(skipped) } : {}),
        });
      } else {
        addToast({
          variant: 'danger',
          title: t('Dismissed {{succeeded}}, but {{failed}} failed to dismiss', {
            succeeded: results.length - failures.length,
            failed: failures.length,
          }),
          description:
            skipped > 0
              ? `${getErrorMessage(failures[0].reason)} — ${keptAnnouncementsText(skipped)}`
              : getErrorMessage(failures[0].reason),
        });
      }
      setClearAllOpen(false);
    } catch (clearAllFailure) {
      setClearAllError(getErrorMessage(clearAllFailure));
    } finally {
      setClearAllPending(false);
    }
  };

  const kebabActions: ResourceAction[] = [];
  if (unreadCount > 0) {
    kebabActions.push({
      label: t('Mark all as read'),
      onClick: openMarkAll,
    });
  }
  if (total > 0) {
    kebabActions.push({
      label: t('Dismiss all'),
      onClick: () => setClearAllOpen(true),
    });
  }

  const renderItem = (notification: Notification) => {
    const spec = notification.spec;
    const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
    // No announcement special-casing: copies carry read state like any row.
    const isUnread = spec?.state === NotificationState.UNREAD;
    const isAnnouncement = spec?.kind === NotificationKind.ANNOUNCEMENT;
    const readStateText = isUnread ? t('Unread') : t('Read');
    const resourcePath = notificationResourcePath(spec?.object);
    const actions: ResourceAction[] = [
      isUnread
        ? {
            label: t('Mark as read'),
            onClick: () => void setNotificationState(notification, NotificationState.READ),
          }
        : {
            label: t('Mark as unread'),
            onClick: () => void setNotificationState(notification, NotificationState.UNREAD),
          },
    ];
    if (canDismiss(notification, role)) {
      actions.push({
        label: t('Dismiss'),
        onClick: () => setDismissTarget(notification),
      });
    }
    return (
      <NotificationDrawerListItem
        key={notification.id}
        variant={severityDrawerVariant[severity]}
        isRead={!isUnread}
        readStateScreenReaderText={readStateText}
        onClick={() => void onItemClick(notification)}
      >
        <NotificationDrawerListItemHeader
          title={spec?.title ?? t('Notification')}
          truncateTitle={2}
          variant={severityDrawerVariant[severity]}
        >
          {actions.length > 0 ? (
            <div
              role="presentation"
              onClick={(event) => event.stopPropagation()}
              onKeyDown={(event) => event.stopPropagation()}
            >
              <ResourceActionsMenu
                ariaLabel={t('Actions for {{name}}', {
                  name: spec?.title ?? t('Notification'),
                })}
                actions={actions}
              />
            </div>
          ) : null}
        </NotificationDrawerListItemHeader>
        <NotificationDrawerListItemBody
          timestamp={timeAgo(notification.metadata?.creationTimestamp, t)}
        >
          <Stack hasGutter>
            {spec?.description ? <StackItem>{spec.description}</StackItem> : null}
            {isAnnouncement || resourcePath ? (
              <StackItem>
                <Flex alignItems={{ default: 'alignItemsCenter' }} gap={{ default: 'gapSm' }}>
                  {isAnnouncement ? (
                    <Label color="purple" isCompact>
                      {t('Announcement')}
                    </Label>
                  ) : null}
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
                </Flex>
              </StackItem>
            ) : null}
          </Stack>
        </NotificationDrawerListItemBody>
      </NotificationDrawerListItem>
    );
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
          <ResourceActionsMenu ariaLabel={t('Notification actions')} actions={kebabActions} />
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
                      <NotificationDrawerList aria-label={t('Critical notifications')}>
                        {critical.map(renderItem)}
                      </NotificationDrawerList>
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
                      <NotificationDrawerList aria-label={t('Other notifications')}>
                        {other.map(renderItem)}
                      </NotificationDrawerList>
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
      {detailTarget ? (
        <NotificationDetailModal
          notification={detailTarget}
          onClose={() => setDetailTarget(undefined)}
        />
      ) : null}
      {dismissTarget ? (
        <DeleteResourceModal
          resourceName={dismissTarget.spec?.title ?? t('Notification')}
          confirmVariant="primary"
          label={
            dismissTarget.spec?.kind === NotificationKind.ANNOUNCEMENT
              ? t(
                  'This deletes the announcement for everyone in its audience. This cannot be undone.',
                )
              : t('This removes the notification from your inbox.')
          }
          errorLabel={t('Failed to dismiss the notification')}
          title={t('Dismiss notification?')}
          confirmLabel={t('Dismiss')}
          mutation={deleteResource}
          variables={{ id: dismissTarget.id }}
          onClose={() => setDismissTarget(undefined)}
          onSuccess={() => {
            addToast({ title: t('Notification dismissed'), variant: 'success' });
            setDismissTarget(undefined);
          }}
        />
      ) : null}
      {markAllOpen ? (
        <MarkAllAsReadDialog
          unreadCount={unreadCount}
          isPending={markAllPending}
          error={markAllError}
          onConfirm={markAllAsRead}
          onClose={closeMarkAll}
        />
      ) : null}
      {clearAllOpen ? (
        <ClearAllDialog
          isPending={clearAllPending}
          error={clearAllError}
          onConfirm={clearAll}
          onClose={() => setClearAllOpen(false)}
        />
      ) : null}
    </>
  );
};

export default NotificationCenter;
