import { useEffect, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Alert,
  Button,
  EmptyState,
  EmptyStateBody,
  Flex,
  Icon,
  Label,
  Modal,
  ModalBody,
  ModalFooter,
  ModalHeader,
  Pagination,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
  ToolbarToggleGroup,
  Tooltip,
  Truncate,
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
  useListAllResources,
  useListResource,
  useUpdateResource,
} from '@osac/ui-components/api/use-resource';
import {
  UNREAD_INBOX_FILTER,
  notificationsListFilter,
} from '@osac/ui-components/api/v1/notifications';
import { severityPresentation } from '@osac/ui-components/components/Notification/severity';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import MultiSelectFilter, {
  type FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import QuotaActionsMenu, {
  type QuotaAction,
} from '@osac/ui-components/components/Quota/shared/QuotaActionsMenu';
import DeleteResourceModal from '@osac/ui-components/components/Resource/DeleteResourceModal';
import { useToast } from '@osac/ui-components/components/Toast/useToast';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import NotificationDetailModal, { SEVERITY_ICON, canDismiss } from './NotificationDetailModal';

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

const createdMs = (notification: Notification): number => {
  const seconds = notification.metadata?.creationTimestamp?.seconds;
  return seconds === undefined ? 0 : Number(seconds) * 1000;
};

const sortNewestFirst = (items: readonly Notification[]): Notification[] =>
  [...items].sort((a, b) => createdMs(b) - createdMs(a));

const InboxTable = () => {
  const { t } = useTranslation();
  const { role } = useSession();
  const { addToast } = useToast();
  const [, setSearchParams] = useSearchParams();
  const [page, setPage] = useState(1);
  const [detailTarget, setDetailTarget] = useState<Notification>();
  const [dismissTarget, setDismissTarget] = useState<Notification>();
  const [markAllOpen, setMarkAllOpen] = useState(false);
  const [markAllPending, setMarkAllPending] = useState(false);
  const [markAllError, setMarkAllError] = useState<string>();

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
    severity: severityFilter,
    state: stateFilter,
    search: search || undefined,
  });
  const markAllFilter = filter ? `(${UNREAD_INBOX_FILTER}) && (${filter})` : UNREAD_INBOX_FILTER;

  const { data, isLoading, isPlaceholderData, error } = useListResource(Notifications, {
    offset: (page - 1) * PAGE_SIZE,
    limit: PAGE_SIZE,
    filter,
  });
  const { data: unreadData, isLoading: unreadLoading } = useListResource(Notifications, {
    filter: markAllFilter,
    limit: 1,
  });
  const markAllQuery = useListAllResources(Notifications, markAllFilter, { enabled: false });
  const updateResource = useUpdateResource(Notifications);
  const deleteResource = useDeleteResource(Notifications);

  const rows = useMemo(() => sortNewestFirst(data?.items ?? []), [data?.items]);
  const total = data?.total ?? 0;
  const unreadCount = unreadData?.total ?? 0;
  const lastPage = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const currentPage = Math.min(page, lastPage);

  useEffect(() => {
    setPage(1);
  }, [filter]);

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
        updateMask: { paths: ['spec.state'] },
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

  const markAllAsRead = async () => {
    setMarkAllPending(true);
    setMarkAllError(undefined);
    try {
      const result = await markAllQuery.refetch();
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
                <Button
                  variant="secondary"
                  isDisabled={unreadCount === 0 || unreadLoading || markAllPending}
                  isLoading={markAllPending}
                  onClick={() => setMarkAllOpen(true)}
                >
                  {t('Mark all as read')}
                </Button>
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
                <Button variant="link" onClick={clearAllFilters}>
                  {t('Clear filters')}
                </Button>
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
                  const severity = spec?.severity ?? NotificationSeverity.UNSPECIFIED;
                  const presentation = severityPresentation[severity];
                  const SeverityIcon = SEVERITY_ICON[severity];
                  const isInbox = spec?.kind === NotificationKind.EVENT;
                  const isUnread = isInbox && spec?.state === NotificationState.UNREAD;
                  const source =
                    spec?.source ||
                    (spec?.kind === NotificationKind.ANNOUNCEMENT ? t('Announcement') : undefined);
                  const actions: QuotaAction[] = [];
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
                        <Flex
                          alignItems={{ default: 'alignItemsCenter' }}
                          gap={{ default: 'gapSm' }}
                        >
                          <Icon status={presentation.iconStatus} isInline>
                            <SeverityIcon aria-hidden />
                          </Icon>
                          <Label color={presentation.color} isCompact>
                            {t(presentation.labelKey)}
                          </Label>
                        </Flex>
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
                            {isUnread ? <strong>{spec?.title}</strong> : (spec?.title ?? '—')}
                          </Button>
                          {spec?.kind === NotificationKind.ANNOUNCEMENT ? (
                            <Label color="purple" isCompact>
                              {t('Announcement')}
                            </Label>
                          ) : null}
                        </Flex>
                      </Td>
                      <Td dataLabel={t('Source')}>
                        {source ? (
                          <Tooltip content={source}>
                            <Truncate content={source} maxCharsDisplayed={32} />
                          </Tooltip>
                        ) : (
                          '—'
                        )}
                      </Td>
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={notification.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <QuotaActionsMenu
                          ariaLabel={t('Actions for {{title}}', {
                            title: spec?.title ?? notification.id,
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
          resourceName={dismissTarget.spec?.title ?? dismissTarget.id}
          title={t('Dismiss notification?')}
          label={t('This removes the notification from your inbox.')}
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
        <Modal
          variant="small"
          isOpen
          onClose={markAllPending ? undefined : () => setMarkAllOpen(false)}
          aria-labelledby="mark-all-read-title"
        >
          <ModalHeader title={t('Mark all as read?')} labelId="mark-all-read-title" />
          <ModalBody>
            <Stack hasGutter>
              <StackItem>
                <p>
                  {t('Mark all {{count}} unread notifications as read?', { count: unreadCount })}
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
              isDisabled={markAllPending}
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
    </Stack>
  );
};

export default InboxTable;
