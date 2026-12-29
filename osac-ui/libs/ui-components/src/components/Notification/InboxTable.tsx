import { useState } from 'react';
import {
  Button,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
  Flex,
  Label,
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
import { cel } from '@osac/ui-components/api/cel';
import { useListResource } from '@osac/ui-components/api/use-resource';
import {
  NEWEST_FIRST_ORDER,
  markAllAsReadFilter,
  myRowsListFilter,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ActionsMenu, { type Action } from '@osac/ui-components/components/Primitives/ActionsMenu';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import MultiSelectFilter, {
  type FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import SingleSelectFilter from '@osac/ui-components/components/Primitives/SingleSelectFilter';
import { Timestamp } from '@osac/ui-components/components/Primitives/Timestamp';
import TruncatedText from '@osac/ui-components/components/Primitives/TruncatedText';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import MarkAllAsReadDialog from './MarkAllAsReadDialog';
import NotificationDetailModal from './NotificationDetailModal';
import SeverityLabel from './SeverityLabel';
import { useMarkAllAsRead } from './useMarkAllAsRead';
import { useNotificationRowActions } from './useNotificationRowActions';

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

const FILTER_PARAMS = [SEVERITY_PARAM, STATE_PARAM];

/** Per-row actions: the shared mark/dismiss behavior behind the kebab menu. */
const InboxRowActions = ({
  notification,
  onViewDetails,
}: {
  notification: Notification;
  onViewDetails: () => void;
}) => {
  const { t } = useTranslation();
  const { canDismiss, canMarkRead, canMarkUnread, markState, requestDismiss, dismissModal } =
    useNotificationRowActions(notification);
  const spec = notification.spec;

  const actions: Action[] = [];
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
  actions.push({ label: t('View details'), onClick: onViewDetails });
  if (canDismiss) {
    actions.push({ label: t('Dismiss'), onClick: requestDismiss });
  }

  return (
    <>
      <ActionsMenu ariaLabel={t('Actions for {{name}}', { name: spec?.title })} actions={actions} />
      {dismissModal}
    </>
  );
};

const InboxTable = () => {
  const { t } = useTranslation();
  const { username } = useSession();
  const [detailTarget, setDetailTarget] = useState<Notification>();
  const [searchResetKey, setSearchResetKey] = useState(0);

  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [severityParamFilter, toggleSeverityFilter, clearSeverityFilter] = useArrayPageFilter(
    SEVERITY_PARAM,
    isSeverityFilterValue,
  );
  // Read and unread are mutually exclusive, so the state filter is single-select.
  const [stateParam, setStateParam] = usePageFilter(STATE_PARAM);

  const severityFilter = severityParamFilter.map((value) => SEVERITY_FILTER_TO_ENUM[value]);
  const stateFilter = isStateFilterValue(stateParam) ? [STATE_FILTER_TO_ENUM[stateParam]] : [];
  // The inbox lists only the caller's own rows: the server's List scope also
  // shows master announcements to the admins who manage them, and no kinds
  // restriction applies — announcement copies are normal inbox rows. The
  // state clause carries the active Read/Unread tab.
  const filter = cel<Notification>((builder) =>
    builder.and(
      myRowsListFilter(username),
      notificationsListFilter({
        severity: severityFilter,
        state: stateFilter,
        search,
      }),
    ),
  );
  // "Mark all as read" is an operation, not a view: it never reuses the list
  // filter. markAllAsReadFilter builds its own predicate — the caller's own
  // unread rows matching the search and severity criteria, never the tab's
  // state clause — so the button stays enabled whenever unread rows match on
  // any tab, and the bulk update stays inside the caller's rows.
  const markAllFilter = markAllAsReadFilter(username, {
    severity: severityFilter,
    search,
  });

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();
  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Notifications, {
    filter,
    order: NEWEST_FIRST_ORDER,
    limit,
    offset,
  });
  const rows = data?.items ?? [];
  const total = data?.total ?? 0;
  const isLoading = dataLoading || isPlaceholderData;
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

  const isFiltered = Boolean(search || severityParamFilter.length || stateParam);
  const showEmptyState = !isLoading && !error && rows.length === 0;
  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const severityOptions: FilterOption<SeverityFilterValue>[] = [
    { value: 'info', label: t('Info') },
    { value: 'warning', label: t('Warning') },
    { value: 'critical', label: t('Critical') },
  ];
  const stateOptions: FilterOption<StateFilterValue>[] = [
    { value: 'unread', label: t('Unread') },
    { value: 'read', label: t('Read') },
  ];

  const emptyState = isFiltered ? (
    <EmptyState titleText={t('No notifications match your filters')} headingLevel="h2">
      <EmptyStateBody>{t('Try a different severity, state, or search term.')}</EmptyStateBody>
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
  );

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
                <SingleSelectFilter
                  label={t('State')}
                  options={stateOptions}
                  selected={isStateFilterValue(stateParam) ? stateParam : undefined}
                  onSelect={(value) => setStateParam(value)}
                  onClear={() => setStateParam('')}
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
                  placeholder={t('Search notifications')}
                  value={search}
                  onChange={(value) => setSearch(value)}
                  resetKey={searchResetKey}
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
        <ListPagePaginatedBody
          hidePagination={dataLoading || showEmptyState}
          itemCount={total}
          limit={limit}
          page={page}
          setPage={setPage}
          setLimit={setLimit}
          isLoading={isLoading}
          error={error}
        >
          {showEmptyState ? (
            emptyState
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
                  const isUnread = spec?.state === NotificationState.UNREAD;
                  const isAnnouncement = spec?.kind === NotificationKind.ANNOUNCEMENT;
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
                                <strong>
                                  <TruncatedText content={spec?.title} maxLines={2} />
                                </strong>
                                <span className="pf-v6-screen-reader">{t('Unread')}</span>
                              </>
                            ) : (
                              <TruncatedText content={spec?.title} maxLines={2} />
                            )}
                          </Button>
                          {isAnnouncement ? (
                            <Label color="purple" isCompact>
                              {t('Announcement')}
                            </Label>
                          ) : null}
                        </Flex>
                      </Td>
                      <Td dataLabel={t('Source')}>
                        <TruncatedText content={spec?.source} maxLines={1} />
                      </Td>
                      <Td dataLabel={t('Created')}>
                        <Timestamp value={notification.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell>
                        <InboxRowActions
                          notification={notification}
                          onViewDetails={() => setDetailTarget(notification)}
                        />
                      </Td>
                    </Tr>
                  );
                })}
              </Tbody>
            </Table>
          )}
        </ListPagePaginatedBody>
      </StackItem>
      {detailTarget ? (
        <NotificationDetailModal
          notification={detailTarget}
          onClose={() => setDetailTarget(undefined)}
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
