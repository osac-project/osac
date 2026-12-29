import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import {
  Button,
  EmptyState,
  EmptyStateActions,
  EmptyStateBody,
  EmptyStateFooter,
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
  NotificationSeverity,
  NotificationState,
  Notifications,
} from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import {
  byCreationTimestampDesc,
  markAllAsReadFilter,
  myRowsListFilter,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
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
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import MarkAllAsReadDialog from './MarkAllAsReadDialog';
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

const TITLE_COLUMN_WIDTH = 50;
const SEVERITY_COLUMN_WIDTH = 10;
const STATUS_COLUMN_WIDTH = 10;
const RECEIVED_COLUMN_WIDTH = 20;
const ACTIONS_COLUMN_WIDTH = 10;

const FILTER_PARAMS = [SEVERITY_PARAM, STATE_PARAM];

/** Per-row actions: the shared mark/delete behavior behind the kebab menu. */
const InboxRowActions = ({
  notification,
  onViewDetails,
}: {
  notification: Notification;
  onViewDetails: () => void;
}) => {
  const { t } = useTranslation();
  const { canDelete, canMarkRead, canMarkUnread, markState, requestDelete, deleteModal } =
    useNotificationRowActions(notification);
  const spec = notification.spec;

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
      <ActionsMenu ariaLabel={t('Actions for {{name}}', { name: spec?.title })} actions={actions} />
      {deleteModal}
    </>
  );
};

const InboxTable = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { username } = useSession();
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

  const { data, isLoading, error } = useListAllResources(Notifications, filter);
  const rows = [...(data?.items ?? [])].sort(byCreationTimestampDesc);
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

  const openNotification = (notification: Notification) =>
    navigate(`/notifications/${notification.id}`);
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
                  showCount={false}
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
                  placeholder={t('Filter by title or message')}
                  value={search}
                  onChange={(value) => setSearch(value)}
                  resetKey={searchResetKey}
                  aria-label={t('Filter by title or message')}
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
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          {showEmptyState ? (
            emptyState
          ) : (
            <Table aria-label={t('Notifications')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th width={TITLE_COLUMN_WIDTH}>{t('Title')}</Th>
                  <Th width={SEVERITY_COLUMN_WIDTH} className="pf-v6-u-text-align-end">{t('Severity')}</Th>
                  <Th width={STATUS_COLUMN_WIDTH} className="pf-v6-u-text-align-end">{t('Status')}</Th>
                  <Th width={RECEIVED_COLUMN_WIDTH} className="pf-v6-u-text-align-end">{t('Received')}</Th>
                  <Th aria-label={t('Actions')} width={ACTIONS_COLUMN_WIDTH} className="pf-v6-u-text-align-end" />
                </Tr>
              </Thead>
              <Tbody>
                {rows.map((notification) => {
                  const spec = notification.spec;
                  const isUnread = spec?.state === NotificationState.UNREAD;
                  return (
                    <Tr key={notification.id}>
                      <Td dataLabel={t('Title')} width={TITLE_COLUMN_WIDTH}>
                        <Button
                          variant="link"
                          isInline
                          onClick={() => openNotification(notification)}
                        >
                          {isUnread ? (
                            <strong>
                              <TruncatedText content={spec?.title} maxCharsDisplayed={80} />
                            </strong>
                          ) : (
                            <TruncatedText content={spec?.title} maxCharsDisplayed={80} />
                          )}
                        </Button>
                      </Td>
                      <Td dataLabel={t('Severity')} width={SEVERITY_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                        <SeverityLabel severity={spec?.severity} />
                      </Td>
                      <Td dataLabel={t('Status')} width={STATUS_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                        {isUnread ? t('Unread') : t('Read')}
                      </Td>
                      <Td dataLabel={t('Received')} width={RECEIVED_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                        <Timestamp value={notification.metadata?.creationTimestamp} />
                      </Td>
                      <Td dataLabel={t('Actions')} isActionCell width={ACTIONS_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                        <InboxRowActions
                          notification={notification}
                          onViewDetails={() => openNotification(notification)}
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
