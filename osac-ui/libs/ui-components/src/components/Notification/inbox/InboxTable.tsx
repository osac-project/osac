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
} from '@patternfly/react-core';
import InboxIcon from '@patternfly/react-icons/dist/esm/icons/inbox-icon';
import { Table, Tbody, Td, Th, Thead, Tr } from '@patternfly/react-table';

import { type Notification, NotificationState, Notifications } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import {
  byCreationTimestampDesc,
  markAllAsReadFilter,
  myRowsListFilter,
  notificationsListFilter,
} from '@osac/ui-components/components/Notification/notifications';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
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

import {
  FILTER_PARAMS,
  SEVERITY_FILTER_TO_ENUM,
  SEVERITY_PARAM,
  STATE_FILTER_TO_ENUM,
  STATE_PARAM,
  isSeverityFilterValue,
  isStateFilterValue,
} from './filters';
import InboxRowActions from './InboxRowActions';
import InboxToolbar from './InboxToolbar';
import MarkAllAsReadDialog from './MarkAllAsReadDialog';
import SeverityLabel from './SeverityLabel';
import { useMarkAllAsRead } from './useMarkAllAsRead';

const TITLE_COLUMN_WIDTH = 50;
const SEVERITY_COLUMN_WIDTH = 10;
const STATUS_COLUMN_WIDTH = 10;
const RECEIVED_COLUMN_WIDTH = 20;
const ACTIONS_COLUMN_WIDTH = 10;

const InboxTable = () => {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const { username } = useSession();
  const [searchResetKey, setSearchResetKey] = useState(0);

  const [search] = usePageFilter(SEARCH_PARAM);
  const [severityParamFilter] = useArrayPageFilter(SEVERITY_PARAM, isSeverityFilterValue);
  const [stateParam] = usePageFilter(STATE_PARAM);

  const severityFilter = severityParamFilter.map((value) => SEVERITY_FILTER_TO_ENUM[value]);
  const stateFilter = isStateFilterValue(stateParam) ? [STATE_FILTER_TO_ENUM[stateParam]] : [];
  // Own rows only: List also surfaces master announcements to managing admins; the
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
  // Mark all never reuses the list filter: it pins the caller's own unread rows
  // matching the search and severity criteria, so it works from any tab.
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
      <InboxToolbar
        clearAllFilters={clearAllFilters}
        searchResetKey={searchResetKey}
        unreadCount={unreadCount}
        unreadCountLoading={unreadCountLoading}
        unreadCountError={unreadCountError}
        markAllPending={markAllPending}
        onMarkAllOpen={openMarkAll}
      />
      <StackItem>
        <ListPageBody isLoading={isLoading} error={error} mode="inline">
          {showEmptyState ? (
            emptyState
          ) : (
            <Table aria-label={t('Notifications')} variant="compact" borders>
              <Thead>
                <Tr>
                  <Th width={TITLE_COLUMN_WIDTH}>{t('Title')}</Th>
                  <Th width={SEVERITY_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                    {t('Severity')}
                  </Th>
                  <Th width={STATUS_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                    {t('Status')}
                  </Th>
                  <Th width={RECEIVED_COLUMN_WIDTH} className="pf-v6-u-text-align-end">
                    {t('Received')}
                  </Th>
                  <Th
                    aria-label={t('Actions')}
                    width={ACTIONS_COLUMN_WIDTH}
                    className="pf-v6-u-text-align-end"
                  />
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
                      <Td
                        dataLabel={t('Severity')}
                        width={SEVERITY_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        <SeverityLabel severity={spec?.severity} />
                      </Td>
                      <Td
                        dataLabel={t('Status')}
                        width={STATUS_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        {isUnread ? t('Unread') : t('Read')}
                      </Td>
                      <Td
                        dataLabel={t('Received')}
                        width={RECEIVED_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
                        <Timestamp value={notification.metadata?.creationTimestamp} />
                      </Td>
                      <Td
                        dataLabel={t('Actions')}
                        isActionCell
                        width={ACTIONS_COLUMN_WIDTH}
                        className="pf-v6-u-text-align-end"
                      >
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
