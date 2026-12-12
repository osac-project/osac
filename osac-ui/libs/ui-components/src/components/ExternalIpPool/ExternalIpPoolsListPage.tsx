import { useMemo, useState } from 'react';
import {
  Button,
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { ExternalIPPools } from '@osac/types/private';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import ExternalIpPoolCard from './ExternalIpPoolCard';
import { ExternalIpPoolsTable } from './ExternalIpPoolsTable';
import ExternalIpPoolStateFilter from './ExternalIpPoolStateFilter';
import {
  EXTERNAL_IP_POOL_STATE_FILTER_TO_ENUM,
  type ExternalIpPoolStateFilterValue,
  STATE_FILTER_PARAM,
  buildExternalIpPoolListFilter,
  isExternalIpPoolStateFilterValue,
} from './utils';
import { EXTERNAL_IP_POOLS_LIST_PATH } from './values';

const EXTERNAL_IP_POOLS_VIEW_KEY = 'external-ip-pools';

const FILTER_PARAMS = [STATE_FILTER_PARAM];

export const ExternalIpPoolsListPage = () => {
  const { t } = useTranslation();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [stateFilters, toggleStateFilter] = useArrayPageFilter<ExternalIpPoolStateFilterValue>(
    STATE_FILTER_PARAM,
    isExternalIpPoolStateFilterValue,
  );
  const [viewType] = useViewType(EXTERNAL_IP_POOLS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const stateEnumValues = useMemo(
    () => stateFilters.map((value) => EXTERNAL_IP_POOL_STATE_FILTER_TO_ENUM[value]),
    [stateFilters],
  );

  const filter = useMemo(
    () => buildExternalIpPoolListFilter(stateEnumValues, search.trim()),
    [stateEnumValues, search],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(ExternalIPPools, { filter, limit: limit, offset });

  const items = data?.items ?? [];
  const isLoading = dataLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const isFiltered = Boolean(search || stateEnumValues.length);
  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No external IP pools found')} headingLevel="h2">
      <EmptyStateBody>{t('No external IP pools are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No external IP pools match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different state, or search term.')}{' '}
        <Button variant="link" isInline onClick={clearAllFilters}>
          {t('Clear all filters')}
        </Button>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('External IP pools')}
      description={t('Manage external IP address pools for this cloud platform.')}
      error={error}
      actions={
        <CreateButton service={ExternalIPPools} to={`${EXTERNAL_IP_POOLS_LIST_PATH}/create`}>
          {t('Create pool')}
        </CreateButton>
      }
    >
      <Stack>
        <StackItem>
          <ListPageToolbar
            isFiltered={isFiltered}
            onClearAllFilters={showEmptyState ? undefined : clearAllFilters}
          >
            <Toolbar>
              <ToolbarContent>
                <ToolbarGroup>
                  <ExternalIpPoolStateFilter
                    stateFilters={stateFilters}
                    onToggle={toggleStateFilter}
                  />
                  <ToolbarItem>
                    <DebounceSearchInput
                      placeholder={t('Search external IP pools')}
                      value={search}
                      onChange={(v) => setSearch(v)}
                      resetKey={searchResetKey}
                      aria-label={t('Search external IP pools')}
                    />
                  </ToolbarItem>
                </ToolbarGroup>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={EXTERNAL_IP_POOLS_VIEW_KEY} />
                  </ToolbarItem>
                </ToolbarGroup>
              </ToolbarContent>
            </Toolbar>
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
            ) : viewType === 'cards' ? (
              <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                {items.map((pool) => (
                  <GalleryItem key={pool.id}>
                    <ExternalIpPoolCard pool={pool} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <ExternalIpPoolsTable pools={items} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};
