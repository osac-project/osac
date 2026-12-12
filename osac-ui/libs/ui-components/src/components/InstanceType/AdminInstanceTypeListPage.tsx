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

import { InstanceTypes, type InstanceType as PrivateInstanceType } from '@osac/types/private';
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

import AdminInstanceTypeTable from './AdminInstanceTypeTable';
import {
  buildAdminInstanceTypeListFilter,
  isAdminInstanceTypeLifecycleFilter,
} from './ListPage/admin-instance-type-list-filter';
import AdminInstanceTypeCard from './ListPage/AdminInstanceTypeCard';
import AdminInstanceTypeLifecycleFilter from './ListPage/AdminInstanceTypeLifecycleFilter';

const LIFECYCLE_FILTER_PARAM = 'lifecycle';
const ADMIN_INSTANCE_TYPES_VIEW_KEY = 'admin-instance-types-list';

const EMPTY_INSTANCE_TYPES: PrivateInstanceType[] = [];

const FILTER_PARAMS = [LIFECYCLE_FILTER_PARAM];

const AdminInstanceTypeListPage = () => {
  const { t } = useTranslation();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [lifecycleFilters, toggleLifecycleFilter] = useArrayPageFilter(
    LIFECYCLE_FILTER_PARAM,
    isAdminInstanceTypeLifecycleFilter,
  );
  const [viewType] = useViewType(ADMIN_INSTANCE_TYPES_VIEW_KEY);

  const listFilter = useMemo(
    () =>
      buildAdminInstanceTypeListFilter({
        search,
        lifecycles: lifecycleFilters,
      }),
    [lifecycleFilters, search],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data: listResponse,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(InstanceTypes, { filter: listFilter, limit: limit, offset });

  const instanceTypes = listResponse?.items ?? EMPTY_INSTANCE_TYPES;
  const isLoading = dataLoading || isPlaceholderData;
  const total = listResponse?.total ?? 0;

  const isFiltered = Boolean(search.trim() || lifecycleFilters.length);
  const showEmptyState = !isLoading && !error && instanceTypes.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No instance types found')} headingLevel="h2">
      <EmptyStateBody>{t('No instance types are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No instance types match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different lifecycle state or search term.')}{' '}
        <Button variant="link" isInline onClick={clearAllFilters}>
          {t('Clear all filters')}
        </Button>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Instance types')}
      description={t('Manage provider-defined instance types for this cloud platform.')}
      error={error}
      actions={
        <CreateButton service={InstanceTypes} to="/admin/infrastructure/instance-types/create">
          {t('Create instance type')}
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
                <ToolbarItem>
                  <AdminInstanceTypeLifecycleFilter
                    lifecycleFilters={lifecycleFilters}
                    onToggle={toggleLifecycleFilter}
                  />
                </ToolbarItem>
                <ToolbarItem>
                  <DebounceSearchInput
                    placeholder={t('Search by name')}
                    value={search}
                    onChange={setSearch}
                    resetKey={searchResetKey}
                    aria-label={t('Filter instance types by name')}
                  />
                </ToolbarItem>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={ADMIN_INSTANCE_TYPES_VIEW_KEY} />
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
              <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
                {instanceTypes.map((instanceType) => (
                  <GalleryItem key={instanceType.id}>
                    <AdminInstanceTypeCard instanceType={instanceType} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <AdminInstanceTypeTable instanceTypes={instanceTypes} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default AdminInstanceTypeListPage;
