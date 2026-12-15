import { useEffect, useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Alert,
  Badge,
  Button,
  Content,
  EmptyState,
  EmptyStateBody,
  Icon,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Stack,
  StackItem,
} from '@patternfly/react-core';
import InboxIcon from '@patternfly/react-icons/dist/esm/icons/inbox-icon';
import TimesIcon from '@patternfly/react-icons/dist/esm/icons/times-icon';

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
  UNREAD_INBOX_FILTER,
  notificationResourcePath,
} from '@osac/ui-components/api/v1/notifications';
import { severityPresentation } from '@osac/ui-components/components/Notification/severity';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import QuotaActionsMenu, {
  type QuotaAction,
} from '@osac/ui-components/components/Quota/shared/QuotaActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import NotificationDetailModal, {
  SEVERITY_ICON,
  canDismiss,
  canDismissAnnouncement,
} from './NotificationDetailModal';
import { timeAgo } from './timeAgo';

import './NotificationCenter.css';

const SECTION_LIMIT = 10;

const createdMs = (notification: Notification): number => {
  const seconds = notification.metadata?.creationTimestamp?.seconds;
  return seconds === undefined ? 0 : Number(seconds) * 1000;
};

const sortNewestFirst = (items: readonly Notification[]): Notification[] =>
  [...items].sort((a, b) => createdMs(b) - createdMs(a));

interface NotificationCenterProps {
  onClose: () => void;
}

const NotificationCenter = ({ onClose }: NotificationCenterProps) => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const navigate = useNavigate();
  const [detailTarget, setDetailTarget] = useState<Notification>();
  const [dismissTarget, setDismissTarget] = useState<Notification>();
  const [markAllOpen, setMarkAllOpen] = useState(false);
  const [clearAllOpen, setClearAllOpen] = useState(false);
  const [markAllPending, setMarkAllPending] = useState(false);
  const [clearAllPending, setClearAllPending] = useState(false);
  const [markAllError, setMarkAllError] = useState<string>();
  const [clearAllError, setClearAllError] = useState<string>();
  const [dismissError, setDismissError] = useState<string>();

  const { data, isLoading, isPlaceholderData, error } = useListResource(Notifications, {
    limit: 50,
  });
  const { data: unreadData, isLoading: unreadLoading } = useListResource(Notifications, {
    filter: UNREAD_INBOX_FILTER,
    limit: 1,
  });
  const allUnreadQuery = useListAllResources(Notifications, UNREAD_INBOX_FILTER, {
    enabled: false,
  });
  const allVisibleQuery = useListAllResources(Notifications, undefined, { enabled: false });
  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const unreadCount = unreadData?.total ?? 0;
  const notifications = useMemo(() => sortNewestFirst(data?.items ?? []), [data?.items]);
  const criticalAll = notifications.filter(
    (notification) => notification.spec?.severity === NotificationSeverity.CRITICAL,
  );
  const otherAll = notifications.filter(
    (notification) => notification.spec?.severity !== NotificationSeverity.CRITICAL,
  );
  const critical = criticalAll.slice(0, SECTION_LIMIT);
  const other = otherAll.slice(0, SECTION_LIMIT);
  const truncated = criticalAll.length > SECTION_LIMIT || otherAll.length > SECTION_LIMIT;
  const allPath = role === 'admin' ? '/admin/notifications' : '/notifications';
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
    navigate(allPath);
  };

  const setNotificationState = (notification: Notification, state: NotificationState) => {
    updateResource
      .mutateAsync({
        object: { id: notification.id, spec: { state } },
        updateMask: { paths: ['spec.state'] },
      })
      .catch((updateError: unknown) => {
        addToast({
          title: t('Failed to update the notification'),
          variant: 'danger',
          description: getErrorMessage(updateError),
        });
      });
  };

  const onItemClick = (notification: Notification) => {
    if (
      notification.spec?.kind === NotificationKind.EVENT &&
      notification.spec?.state === NotificationState.UNREAD
    ) {
      setNotificationState(notification, NotificationState.READ);
    }
    setDetailTarget(notification);
  };

  const markAllAsRead = async () => {
    setMarkAllPending(true);
    setMarkAllError(undefined);
    try {
      const result = await allUnreadQuery.refetch();
      const items = result.data?.items ?? [];
      const results = await Promise.allSettled(
        items.map((item) =>
          updateResource.mutateAsync({
            object: { id: item.id, spec: { state: NotificationState.READ } },
            updateMask: { paths: ['spec.state'] },
          }),
        ),
      );
      const failures = results.filter(
        (outcome): outcome is PromiseRejectedResult => outcome.status === 'rejected',
      );
      const succeeded = results.length - failures.length;
      if (failures.length === 0) {
        addToast({
          variant: 'success',
          title: t('Marked {{count}} as read', { count: succeeded }),
        });
      } else {
        addToast({
          variant: 'danger',
          title: t('Marked {{succeeded}} as read, {{failed}} failed', {
            succeeded,
            failed: failures.length,
          }),
          description: getErrorMessage(failures[0].reason),
        });
      }
      setMarkAllOpen(false);
    } catch (markAllFailure) {
      setMarkAllError(getErrorMessage(markAllFailure));
    } finally {
      setMarkAllPending(false);
    }
  };

  const clearAll = async () => {
    setClearAllPending(true);
    setClearAllError(undefined);
    try {
      const result = await allVisibleQuery.refetch();
      const items = result.data?.items ?? [];
      const manageable = items.filter(
        (notification) =>
          notification.spec?.kind !== NotificationKind.ANNOUNCEMENT ||
          canDismissAnnouncement(role, notification.spec?.scope),
      );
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
          title: t('Dismissed {{count}} notifications', { count: manageable.length }),
          ...(skipped > 0
            ? {
                description: t('{{count}} announcements you cannot dismiss were kept.', {
                  count: skipped,
                }),
              }
            : {}),
        });
      } else {
        addToast({
          variant: 'danger',
          title: t('Dismissed {{succeeded}}, but {{failed}} failed to dismiss', {
            succeeded: results.length - failures.length,
            failed: failures.length,
          }),
          description: getErrorMessage(failures[0].reason),
        });
      }
      setClearAllOpen(false);
    } catch (clearAllFailure) {
      setClearAllError(getErrorMessage(clearAllFailure));
    } finally {
      setClearAllPending(false);
    }
  };

  const dismiss = async () => {
    if (!dismissTarget) {
      return;
    }
    setDismissError(undefined);
    try {
      await deleteResource.mutateAsync({ id: dismissTarget.id });
      addToast({ title: t('Notification dismissed'), variant: 'success' });
      setDismissTarget(undefined);
    } catch (dismissFailure) {
      setDismissError(getErrorMessage(dismissFailure));
    }
  };

  const kebabActions: QuotaAction[] = [];
  if (unreadCount > 0) {
    kebabActions.push({
      label: t('Mark all as read'),
      onClick: () => setMarkAllOpen(true),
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
    const presentation = severityPresentation[severity];
    const SeverityIcon = SEVERITY_ICON[severity];
    const isInbox = spec?.kind === NotificationKind.EVENT;
    const isUnread = isInbox && spec?.state === NotificationState.UNREAD;
    const isAnnouncement = spec?.kind === NotificationKind.ANNOUNCEMENT;
    const resourcePath = notificationResourcePath(spec?.object);
    const actions: QuotaAction[] = [];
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
      <div key={notification.id} className="notification-center-item">
        <Icon status={presentation.iconStatus} isInline>
          <SeverityIcon aria-hidden />
        </Icon>
        <span className="notification-center-item-body">
          {isUnread ? <span className="notification-center-sr-only">{t('Unread')}</span> : null}
          <Button variant="link" isInline onClick={() => onItemClick(notification)}>
            {isUnread ? <strong>{spec?.title}</strong> : spec?.title}
          </Button>
          {spec?.description ? (
            <span className="notification-center-item-description">{spec.description}</span>
          ) : null}
          <span className="notification-center-item-meta">
            <span>{timeAgo(notification.metadata?.creationTimestamp)}</span>
            {isAnnouncement ? (
              <Label color="purple" isCompact>
                {t('Announcement')}
              </Label>
            ) : null}
            {resourcePath ? (
              <Button
                variant="link"
                isInline
                onClick={() => {
                  onClose();
                  navigate(resourcePath);
                }}
              >
                {t('Open')}
              </Button>
            ) : null}
          </span>
        </span>
        {isUnread ? <span className="notification-center-unread-dot" aria-hidden="true" /> : null}
        <QuotaActionsMenu
          ariaLabel={t('Actions for {{title}}', {
            title: spec?.title ?? notification.id,
          })}
          actions={actions}
        />
      </div>
    );
  };

  const renderSection = (title: string, items: Notification[], total: number, danger: boolean) => {
    if (items.length === 0) {
      return null;
    }
    return (
      <section aria-label={title}>
        <div className="notification-center-section-header">
          <Content component="h3">{title}</Content>
          <Badge color={danger ? 'red' : 'blue'}>{total}</Badge>
        </div>
        {items.map(renderItem)}
      </section>
    );
  };

  return (
    <>
      <div className="notification-center-backdrop" aria-hidden="true" onClick={onClose} />
      <aside role="dialog" aria-label={t('Notifications')} className="notification-center-panel">
        <header className="notification-center-header">
          <div>
            <Content component="h2">{t('Notifications')}</Content>
            <span className="notification-center-subtitle">
              {t('{{count}} unread', { count: unreadCount })}
            </span>
          </div>
          <div className="notification-center-header-actions">
            <QuotaActionsMenu ariaLabel={t('Notification actions')} actions={kebabActions} />
            <Button
              variant="plain"
              icon={<TimesIcon />}
              aria-label={t('Close')}
              onClick={onClose}
            />
          </div>
        </header>
        <div className="notification-center-subheader">
          <Button variant="link" isInline onClick={viewAll}>
            {t('View all notifications')}
          </Button>
        </div>
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error} mode="inline">
          <div className="notification-center-scroll">
            {notifications.length === 0 ? (
              <EmptyState icon={InboxIcon} titleText={t('No notifications yet')} headingLevel="h3">
                <EmptyStateBody>{t('You are all caught up.')}</EmptyStateBody>
              </EmptyState>
            ) : (
              <>
                {renderSection(t('Critical'), critical, criticalAll.length, true)}
                {renderSection(t('Other alerts'), other, otherAll.length, false)}
                {truncated ? (
                  <div className="notification-center-subheader">
                    <Button variant="link" isInline onClick={viewAll}>
                      {t('View all notifications')}
                    </Button>
                  </div>
                ) : null}
              </>
            )}
          </div>
        </ListPageBody>
      </aside>
      {detailTarget ? (
        <NotificationDetailModal
          notification={detailTarget}
          onClose={() => setDetailTarget(undefined)}
        />
      ) : null}
      {dismissTarget ? (
        <Modal
          variant="small"
          isOpen
          onClose={deleteResource.isPending ? undefined : () => setDismissTarget(undefined)}
          aria-labelledby="notification-center-dismiss-title"
        >
          <ModalHeader
            title={t('Dismiss notification?')}
            titleIconVariant="warning"
            labelId="notification-center-dismiss-title"
          />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                <p>{t('Dismiss this notification? It will be removed from your inbox.')}</p>
              </StackItem>
              {dismissError ? (
                <StackItem>
                  <Alert variant="danger" title={t('Failed to dismiss the notification')} isInline>
                    {dismissError}
                  </Alert>
                </StackItem>
              ) : null}
            </Stack>
          </ModalBody>
          <ModalFooter>
            <Button
              variant="danger"
              isDisabled={deleteResource.isPending}
              isLoading={deleteResource.isPending}
              onClick={dismiss}
            >
              {t('Dismiss')}
            </Button>
            <Button
              variant="link"
              isDisabled={deleteResource.isPending}
              onClick={() => setDismissTarget(undefined)}
            >
              {t('Cancel')}
            </Button>
          </ModalFooter>
        </Modal>
      ) : null}
      {markAllOpen ? (
        <Modal
          variant="small"
          isOpen
          onClose={markAllPending ? undefined : () => setMarkAllOpen(false)}
          aria-labelledby="notification-center-mark-all-title"
        >
          <ModalHeader
            title={t('Mark all as read?')}
            labelId="notification-center-mark-all-title"
          />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                <p>
                  {t('Mark all {{count}} unread notifications as read?', {
                    count: unreadCount,
                  })}
                </p>
              </StackItem>
              {markAllError ? (
                <StackItem>
                  <Alert variant="danger" title={t('Failed to load unread notifications')} isInline>
                    {markAllError}
                  </Alert>
                </StackItem>
              ) : null}
            </Stack>
          </ModalBody>
          <ModalFooter>
            <Button
              variant="primary"
              isDisabled={markAllPending || unreadLoading}
              isLoading={markAllPending}
              onClick={markAllAsRead}
            >
              {t('Mark all as read')}
            </Button>
            <Button
              variant="link"
              isDisabled={markAllPending}
              onClick={() => setMarkAllOpen(false)}
            >
              {t('Cancel')}
            </Button>
          </ModalFooter>
        </Modal>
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
                  <Alert variant="danger" title={t('Failed to dismiss notifications')} isInline>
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
