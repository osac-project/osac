import { useEffect, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Alert,
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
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
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import {
  useDeleteResource,
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import {
  NEWEST_FIRST_ORDER,
  isInboxKind,
  notificationResourcePath,
  notificationStateUpdate,
  notificationsListFilter,
  notificationsPathForRole,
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

import NotificationDetailModal, { canDismiss } from './NotificationDetailModal';
import { timeAgo } from './timeAgo';
import { MarkAllAsReadDialog, useMarkAllAsRead } from './useMarkAllAsRead';

const SECTION_LIMIT = 10;

interface NotificationCenterProps {
  onClose: () => void;
}

const severityVariant = (
  severity: NotificationSeverity,
): 'danger' | 'warning' | 'info' | 'custom' => {
  switch (severity) {
    case NotificationSeverity.CRITICAL:
      return 'danger';
    case NotificationSeverity.WARNING:
      return 'warning';
    case NotificationSeverity.INFO:
      return 'info';
    default:
      return 'custom';
  }
};

const NotificationCenter = ({ onClose }: NotificationCenterProps) => {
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
  const allVisibleQuery = useListAllResources(Notifications, undefined, { enabled: false });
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
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !hasOpenOverlay) {
        onClose();
      }
    };
    document.addEventListener('keydown', onKeyDown);
    return () => document.removeEventListener('keydown', onKeyDown);
  }, [hasOpenOverlay, onClose]);

  const viewAll = () => {
    onClose();
    if (allPath) {
      navigate(allPath);
    }
  };

  const setNotificationState = (notification: Notification, state: NotificationState) => {
    updateResource
      .mutateAsync(notificationStateUpdate({ id: notification.id, state }))
      .catch((updateError: unknown) => {
        addToast({
          title: t('Failed to update the notification'),
          variant: 'danger',
          description: getErrorMessage(updateError),
        });
      });
  };

  const onItemClick = (notification: Notification) => {
    const isUnread =
      isInboxKind(notification.spec?.kind) && notification.spec?.state === NotificationState.UNREAD;
    if (isUnread) {
      setNotificationState(notification, NotificationState.READ);
      setDetailTarget({
        ...notification,
        spec: notification.spec
          ? { ...notification.spec, state: NotificationState.READ }
          : undefined,
      });
      return;
    }
    setDetailTarget(notification);
  };

  const keptAnnouncementsText = (kept: number) =>
    kept === 1
      ? t('{{kept}} announcement you cannot dismiss was kept.', { kept })
      : t('{{kept}} announcements you cannot dismiss were kept.', { kept });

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
      const items = result.data.items;
      const manageable = items.filter((notification) => canDismiss(notification, role));
      const skipped = items.length - manageable.length;
      const results = await Promise.allSettled(
        manageable.map((notification) => deleteResource.mutateAsync({ id: notification.id })),
      );
      const failures = results.filter(
        (outcome): outcome is PromiseRejectedResult => outcome.status === 'rejected',
      );
      if (failures.length === 0) {
        addToast({
          variant: 'success',
          title:
            manageable.length === 1
              ? t('Dismissed 1 notification')
              : t('Dismissed {{dismissed}} notifications', {
                  dismissed: manageable.length,
                }),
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
              ? `${getErrorMessage(failures[0].reason)} ${keptAnnouncementsText(skipped)}`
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
  kebabActions.push({
    label: t('Clear all'),
    isDanger: true,
    onClick: () => setClearAllOpen(true),
  });

  const renderItem = (notification: Notification) => {
    const spec = notification.spec;
    const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
    const isInbox = isInboxKind(spec?.kind);
    const isUnread = isInbox && spec?.state === NotificationState.UNREAD;
    const isAnnouncement = spec?.kind === NotificationKind.ANNOUNCEMENT;
    const resourcePath = notificationResourcePath(spec?.object);
    const actions: ResourceAction[] = [];
    if (isInbox) {
      actions.push(
        isUnread
          ? {
              label: t('Mark as read'),
              onClick: () => setNotificationState(notification, NotificationState.READ),
            }
          : {
              label: t('Mark as unread'),
              onClick: () => setNotificationState(notification, NotificationState.UNREAD),
            },
      );
    }
    if (canDismiss(notification, role)) {
      actions.push({
        label: t('Dismiss'),
        isDanger: true,
        onClick: () => setDismissTarget(notification),
      });
    }
    return (
      <NotificationDrawerListItem
        key={notification.id}
        variant={severityVariant(severity)}
        isRead={!isUnread}
        readStateScreenReaderText={isUnread ? t('Unread') : t('Read')}
        onClick={() => onItemClick(notification)}
      >
        <NotificationDrawerListItemHeader
          title={spec?.title ?? t('Notification')}
          variant={severityVariant(severity)}
        >
          {actions.length > 0 ? (
            <div
              role="presentation"
              onClick={(event) => event.stopPropagation()}
              onKeyDown={(event) => event.stopPropagation()}
            >
              <ResourceActionsMenu
                ariaLabel={t('Actions for {{title}}', {
                  title: spec?.title ?? t('Notification'),
                })}
                actions={actions}
              />
            </div>
          ) : null}
        </NotificationDrawerListItemHeader>
        <NotificationDrawerListItemBody
          timestamp={timeAgo(notification.metadata?.creationTimestamp, new Date(), t)}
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
  const error = criticalQuery.error ?? otherQuery.error;

  return (
    <>
      <NotificationDrawer>
        <NotificationDrawerHeader
          count={unreadCount}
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
                      title={t('Other alerts')}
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
          label={t('Dismiss this notification? It will be removed from your inbox.')}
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
        <Modal
          variant="small"
          isOpen
          onClose={clearAllPending ? undefined : () => setClearAllOpen(false)}
          aria-labelledby="notification-center-clear-all-title"
        >
          <ModalHeader
            title={t('Clear all?')}
            titleIconVariant="warning"
            labelId="notification-center-clear-all-title"
          />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                <p>
                  {t(
                    'This dismisses every notification in your inbox and any announcements you can manage. This cannot be undone.',
                  )}
                </p>
              </StackItem>
              {clearAllError ? (
                <StackItem>
                  <Alert variant="danger" title={t('Failed to load notifications')} isInline>
                    {clearAllError}
                  </Alert>
                </StackItem>
              ) : null}
            </Stack>
          </ModalBody>
          <ModalFooter>
            <Button
              variant="danger"
              isDisabled={clearAllPending}
              isLoading={clearAllPending}
              onClick={clearAll}
            >
              {t('Clear all')}
            </Button>
            <Button
              variant="link"
              isDisabled={clearAllPending}
              onClick={() => setClearAllOpen(false)}
            >
              {t('Cancel')}
            </Button>
          </ModalFooter>
        </Modal>
      ) : null}
    </>
  );
};

export default NotificationCenter;
