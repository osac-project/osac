import { useMemo, useState } from 'react';
import {
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { BareMetalInstanceTypes } from '@osac/types/private';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import { SEARCH_PARAM, usePageFilter } from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import AdminBareMetalInstanceTypeTable from './AdminBareMetalInstanceTypeTable';
import { buildAdminBareMetalInstanceTypeListFilter } from './ListPage/admin-bare-metal-instance-type-list-filter';
import AdminBareMetalInstanceTypeCard from './ListPage/AdminBareMetalInstanceTypeCard';

export const BAREMETAL_INSTANCE_TYPES_LIST_ROUTE = '/admin/infrastructure/baremetal-instance-types';

const ADMIN_BARE_METAL_INSTANCE_TYPES_VIEW_KEY = 'admin-bare-metal-instance-types-list';

const AdminBareMetalInstanceTypeListPage = () => {
  const { t } = useTranslation();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [viewType] = useViewType(ADMIN_BARE_METAL_INSTANCE_TYPES_VIEW_KEY);

  const listFilter = useMemo(() => buildAdminBareMetalInstanceTypeListFilter({ search }), [search]);

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data: listResponse,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(BareMetalInstanceTypes, { filter: listFilter, limit: limit, offset });
  const bareMetalInstanceTypes = listResponse?.items ?? [];
  const isLoading = dataLoading || isPlaceholderData;
  const total = listResponse?.total ?? 0;

  const isFiltered = Boolean(search.trim());
  const showEmptyState = !isLoading && !error && bareMetalInstanceTypes.length === 0;

  const clearAllFilters = useClearAllFilters([], setSearchResetKey);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No bare metal instance types found')} headingLevel="h2">
      <EmptyStateBody>{t('No bare metal instance types are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No bare metal instance types match your filters')} headingLevel="h2">
      <EmptyStateBody>{t('Try a different search term.')}</EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Bare metal instance types')}
      description={t('Manage provider-defined bare metal instance types for this cloud platform.')}
      error={error}
      actions={
        <CreateButton
          service={BareMetalInstanceTypes}
          to="/admin/infrastructure/baremetal-instance-types/create"
        >
          {t('Create bare metal instance type')}
        </CreateButton>
      }
    >
      <Stack>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarFilter
                categoryName={t('Search')}
                labels={search ? [search] : undefined}
                deleteLabel={() => setSearch('')}
              >
                <DebounceSearchInput
                  placeholder={t('Search by name')}
                  value={search}
                  onChange={setSearch}
                  resetKey={searchResetKey}
                  aria-label={t('Filter bare metal instance types by name')}
                />
              </ToolbarFilter>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={ADMIN_BARE_METAL_INSTANCE_TYPES_VIEW_KEY} />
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
            ) : viewType === 'cards' ? (
              <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
                {bareMetalInstanceTypes.map((bareMetalInstanceType) => (
                  <GalleryItem key={bareMetalInstanceType.id}>
                    <AdminBareMetalInstanceTypeCard bareMetalInstanceType={bareMetalInstanceType} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <AdminBareMetalInstanceTypeTable bareMetalInstanceTypes={bareMetalInstanceTypes} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default AdminBareMetalInstanceTypeListPage;
