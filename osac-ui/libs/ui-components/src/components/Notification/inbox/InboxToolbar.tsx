import {
  Button,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
  ToolbarToggleGroup,
  Tooltip,
} from '@patternfly/react-core';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';

import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import MultiSelectFilter, {
  type FilterOption,
} from '@osac/ui-components/components/Primitives/MultiSelectFilter';
import SingleSelectFilter from '@osac/ui-components/components/Primitives/SingleSelectFilter';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { getErrorMessage } from '@osac/ui-components/utils/error';

import {
  SEVERITY_PARAM,
  STATE_PARAM,
  type SeverityFilterValue,
  type StateFilterValue,
  isSeverityFilterValue,
  isStateFilterValue,
} from './filters';

import './InboxToolbar.css';

interface InboxToolbarProps {
  clearAllFilters: () => void;
  searchResetKey: number;
  unreadCount: number;
  unreadCountLoading: boolean;
  unreadCountError: unknown;
  markAllPending: boolean;
  onMarkAllOpen: () => void;
}

const InboxToolbar = ({
  clearAllFilters,
  searchResetKey,
  unreadCount,
  unreadCountLoading,
  unreadCountError,
  markAllPending,
  onMarkAllOpen,
}: InboxToolbarProps) => {
  const { t } = useTranslation();

  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [severityParamFilter, toggleSeverityFilter, clearSeverityFilter] = useArrayPageFilter(
    SEVERITY_PARAM,
    isSeverityFilterValue,
  );
  // Read and unread are mutually exclusive, so the state filter is single-select.
  const [stateParam, setStateParam] = usePageFilter(STATE_PARAM);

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
    <StackItem>
      <ListPageToolbar clearAllFilters={clearAllFilters} className="notifications-inbox-toolbar">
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
                  onClick={onMarkAllOpen}
                >
                  {t('Mark all as read')}
                </Button>
              )}
            </ToolbarItem>
          </ToolbarGroup>
        </ToolbarContent>
      </ListPageToolbar>
    </StackItem>
  );
};

export default InboxToolbar;
