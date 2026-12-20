import { useEffect, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  Flex,
  Label,
  Pagination,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
  ToolbarToggleGroup,
  Tooltip,
} from '@patternfly/react-core';
import InboxIcon from '@patternfly/react-icons/dist/esm/icons/inbox-icon';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import {
  type Notification,
  NotificationKind,
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import {
  useDeleteResource,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import {
  INBOX_NOTIFICATION_KINDS,
  NEWEST_FIRST_ORDER,
  canDismiss,
  isInboxKind,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import MultiSelectFilter, {
  type FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import ResourceActionsMenu, {
  type ResourceAction,
} from '@osac/ui-components/components/Resource/ResourceActionsMenu';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import NotificationDetailModal from './NotificationDetailModal';
import SeverityLabel from './SeverityLabel';
import { MarkAllAsReadDialog, useMarkAllAsRead } from './useMarkAllAsRead';

const PAGE_SIZE = 10;

type SeverityFilterValue = 'info' | 'warning' | 'critical';
const SEVERITY_PARAM = 'severity';
const isSeverityFilterValue = (value: string): value is SeverityFilterValue =>
  value === 'info' || value === 'warning' || value === 'critical';
const SEVERITY_FILTER_TO_ENUM: Record<SeverityFilterValue, NotificationSeverity> = {
  info: NotificationSeverity.INFO,
  warning: NotificationSeverity.WARNING,
  critical: NotificationSeverity.CRITICAL,
};

type StateFilterValue = 'unread' | 'read';
const STATE_PARAM = 'state';
const isStateFilterValue = (value: string): value is StateFilterValue =>
  value === 'unread' || value === 'read';
const STATE_FILTER_TO_ENUM: Record<StateFilterValue, NotificationState> = {
  unread: NotificationState.UNREAD,
  read: NotificationState.READ,
};

const InboxTable = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const [, setSearchParams] = useSearchParams();
  const [page, setPage] = useState(1);
  const [detailTarget, setDetailTarget] = useState<Notification>();
  const [dismissTarget, setDismissTarget] = useState<Notification>();

  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [severityParamFilter, toggleSeverityFilter, clearSeverityFilter] = useArrayPageFilter(
    SEVERITY_PARAM,
    isSeverityFilterValue,
  );
  const [stateParamFilter, toggleStateFilter, clearStateFilter] = useArrayPageFilter(
    STATE_PARAM,
    isStateFilterValue,
  );

  const severityFilter = severityParamFilter.map((value) => SEVERITY_FILTER_TO_ENUM[value]);
  const stateFilter = stateParamFilter.map((value) => STATE_FILTER_TO_ENUM[value]);
  const filter = notificationsListFilter({
    kinds: [...INBOX_NOTIFICATION_KINDS],
    severity: severityFilter,
    state: stateFilter,
    search: search || undefined,
  });
  const markAllFilter = notificationsListFilter({
    severity: severityFilter,
    search: search || undefined,
  });
  const {
    unreadCount,
    unreadCountLoading,
    unreadCountError,
    isOpen: markAllOpen,
    isPending: markAllPending,
    error: markAllError,
    open: openMarkAll,
    close: closeMarkAll,
    confirm: markAllAsRead,
  } = useMarkAllAsRead(markAllFilter);
  const { data, isLoading, isPlaceholderData, error } = useListResource(Notifications, {
    filter,
    order: NEWEST_FIRST_ORDER,
    limit: PAGE_SIZE,
    offset: (page - 1) * PAGE_SIZE,
  });
  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const rows = data?.items ?? [];
  const total = data?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

  // Reset to the first page in the same render the filter changes, so no
  // request goes out with the old offset against the new filter.
  const [previousFilter, setPreviousFilter] = useState(filter);
  if (previousFilter !== filter) {
    setPreviousFilter(filter);
    setPage(1);
  }

  useEffect(() => {
    if (page > lastPage) {
      setPage(lastPage);
    }
  }, [lastPage, page]);

  const isFiltered = Boolean(search || severityParamFilter.length || stateParamFilter.length);

  const clearAllFilters = () => {
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete(SEARCH_PARAM);
        next.delete(SEVERITY_PARAM);
        next.delete(STATE_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  const setNotificationState = (notification: Notification, state: NotificationState) => {
    updateResource
      .mutateAsync({
        object: { id: notification.id, spec: { state } },
      })
      .then(
        () => {
          addToast({
            title: state === NotificationState.READ ? t('Marked as read') : t('Marked as unread'),
            variant: 'success',
          });
        },
        (updateError: unknown) => {
          addToast({
            title: t('Failed to update the notification'),
            variant: 'danger',
            description: getErrorMessage(updateError),
          });
        },
      );
  };

  const severityOptions: FilterOption<SeverityFilterValue>[] = [
    { value: 'info', label: t('Info') },
    { value: 'warning', label: t('Warning') },
    { value: 'critical', label: t('Critical') },
  ];
  const stateOptions: FilterOption<StateFilterValue>[] = [
    { value: 'unread', label: t('Unread') },
    { value: 'read', label: t('Read') },
  ];

  return (
    <Stack hasGutter>
      <StackItem>
        <ListPageToolbar clearAllFilters={clearAllFilters}>
          <ToolbarContent>
            <ToolbarToggleGroup toggleIcon={<RhUiFilterFillIcon />} breakpoint="xl">
              <ToolbarGroup variant="filter-group">
                <MultiSelectFilter
                  label={t('Severity')}
                  options={severityOptions}
                  selected={severityParamFilter}
                  onToggle={toggleSeverityFilter}
                  onClear={clearSeverityFilter}
                />
                <MultiSelectFilter
                  label={t('State')}
                  options={stateOptions}
                  selected={stateParamFilter}
                  onToggle={toggleStateFilter}
                  onClear={clearStateFilter}
                />
              </ToolbarGroup>
            </ToolbarToggleGroup>
            <ToolbarGroup>
              <ToolbarFilter
                categoryName={t('Search')}
                labels={search ? [search] : undefined}
                deleteLabel={() => setSearch('')}
              >
                <DebounceSearchInput
                  placeholder={t('Search notifications…')}
                  value={search}
                  onChange={(value) => setSearch(value)}
                  aria-label={t('Search notifications')}
                />
              </ToolbarFilter>
            </ToolbarGroup>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                {unreadCountError ? (
                  <Tooltip content={getErrorMessage(unreadCountError)}>
                    <span>
                      <Button variant="secondary" isDisabled>
                        {t('Mark all as read')}
                      </Button>
                    </span>
                  </Tooltip>
                ) : (
                  <Button
                    variant="secondary"
                    isDisabled={unreadCount === 0 || unreadCountLoading || markAllPending}
                    isLoading={markAllPending}
                    onClick={openMarkAll}
                  >
                    {t('Mark all as read')}
                  </Button>
                )}
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </ListPageToolbar>
      </StackItem>
      <StackItem>
        <ListPageBody isLoading={isLoading || isPlaceholderData} error={error}>
          {rows.length === 0 ? (
            isFiltered ? (
              <EmptyState titleText={t('No notifications match your filters')} headingLevel="h2">
                <EmptyStateBody>
                  {t('Try a different severity, state, or search term.')}
                </EmptyStateBody>
                <EmptyStateFooter>
                  <EmptyStateActions>
                    <Button variant="link" onClick={clearAllFilters}>
                      {t('Clear filters')}
                    </Button>
                  </EmptyStateActions>
                </EmptyStateFooter>
              </EmptyState>
            ) : (
              <EmptyState icon={InboxIcon} titleText={t('No notifications yet')} headingLevel="h2">
                <EmptyStateBody>
                  {t('Notifications about your workloads and platform activity will show up here.')}
                </EmptyStateBody>
              </EmptyState>
            )
          ) : (
            <Table aria-label={t('Notifications')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th>{t('Severity')}</Th>
                  <Th>{t('Title')}</Th>
                  <Th>{t('Source')}</Th>
                  <Th>{t('Created')}</Th>
                  <Th aria-label={t('Actions')} />
                </Tr>
              </Thead>
              <Tbody>
                {rows.map((notification) => {
                  const spec = notification.spec;
                  const isInbox = isInboxKind(spec?.kind);
                  const isUnread = isInbox && spec?.state === NotificationState.UNREAD;
                  const source =
                    spec?.source ||
                    (spec?.kind === NotificationKind.ANNOUNCEMENT ? t('Announcement') : undefined);
                  const actions: ResourceAction[] = [];
                  if (isInbox && spec?.state === NotificationState.UNREAD) {
                    actions.push({
                      label: t('Mark as read'),
                      onClick: () => setNotificationState(notification, NotificationState.READ),
                    });
                  }
                  if (isInbox && spec?.state === NotificationState.READ) {
                    actions.push({
                      label: t('Mark as unread'),
                      onClick: () => setNotificationState(notification, NotificationState.UNREAD),
                    });
                  }
                  actions.push({
                    label: t('View details'),
                    onClick: () => setDetailTarget(notification),
                  });
                  if (canDismiss(notification, role)) {
                    actions.push({
                      label: t('Dismiss'),
                      isDanger: true,
                      onClick: () => setDismissTarget(notification),
                    });
                  }
                  return (
                    <Tr key={notification.id}>
                      <Td dataLabel={t('Severity')}>
                        <SeverityLabel severity={spec?.severity} />
                      </Td>
                      <Td dataLabel={t('Title')}>
                        <Flex
                          alignItems={{ default: 'alignItemsCenter' }}
                          gap={{ default: 'gapSm' }}
                        >
                          <Button
                            variant="link"
                            isInline
                            onClick={() => setDetailTarget(notification)}
                          >
                            {isUnread ? (
                              <>
                                <strong>{spec?.title}</strong>
                                <span className="pf-v6-screen-reader">{t('Unread')}</span>
                              </>
                            ) : (
                              (spec?.title ?? '—')
                            )}
                          </Button>
                          {spec?.kind === NotificationKind.ANNOUNCEMENT ? (
                            <Label color="purple" isCompact>
                              {t('Announcement')}
                            </Label>
                          ) : null}
                        </Flex>
                      </Td>
                      <Td dataLabel={t('Source')}>
                        {source ? <TruncatedText content={source} maxCharsDisplayed={32} /> : '—'}
                      </Td>
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={notification.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <ResourceActionsMenu
                          ariaLabel={t('Actions for {{title}}', {
                            title: spec?.title ?? t('Notification'),
                          })}
                          actions={actions}
                        />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPageBody>
      </StackItem>
      {total > PAGE_SIZE ? (
        <StackItem>
          <Pagination
            itemCount={total}
            perPage={PAGE_SIZE}
            page={currentPage}
            onSetPage={(_event, next) => setPage(next)}
            isCompact
          />
        </StackItem>
      ) : null}
      {detailTarget ? (
        <NotificationDetailModal
          notification={detailTarget}
          onClose={() => setDetailTarget(undefined)}
        />
      ) : null}
      {dismissTarget ? (
        <DeleteResourceModal
          resourceName={dismissTarget.spec?.title ?? t('Notification')}
          title={t('Dismiss notification?')}
          label={
            dismissTarget.spec?.kind === NotificationKind.ANNOUNCEMENT
              ? t(
                  'This deletes the announcement for everyone in its audience. This cannot be undone.',
                )
              : t('This removes the notification from your inbox.')
          }
          errorLabel={t('Failed to dismiss the notification')}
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
    </Stack>
  );
};

export default InboxTable;
