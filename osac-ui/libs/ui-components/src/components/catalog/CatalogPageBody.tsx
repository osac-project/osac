import { useMemo, useState } from 'react';
import type { DescMessage } from '@bufbuild/protobuf';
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

import { useListResource } from '@osac/ui-components/api/use-resource';
import { buildCatalogListFilter } from '@osac/ui-components/components/catalog/catalog-item-list-filter';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import CatalogItemCard from './CatalogItemCard';
import {
  CATALOG_ITEMS_VIEW_KEY,
  type CatalogItemKind,
  CatalogItemListResultData,
  PUBLISHED_FILTER_PARAM,
  TENANT_FILTER_PARAM,
  getCatalogItemRef,
  isCatalogItemList,
  isCatalogPublishedFilter,
} from './catalogItemDisplay';
import { useCatalogItemResourceLookups } from './catalogItemResourceLookups';
import CatalogItemTable from './CatalogItemTable';
import CatalogPublishedStatusFilter from './CatalogPublishedStatusFilter';
import CatalogTenantFilter from './CatalogTenantFilter';

const FILTER_PARAMS = [PUBLISHED_FILTER_PARAM, TENANT_FILTER_PARAM];

interface CatalogPageProps {
  routeKind: CatalogItemKind;
}

const CatalogPageBody = ({ routeKind }: CatalogPageProps) => {
  const { t } = useTranslation();
  const { enabledServices, role } = useSession();

  const [searchFilter, setSearchFilter] = usePageFilter(SEARCH_PARAM);

  const [publishedFilterParam, setPublishedFilterParam] = usePageFilter(PUBLISHED_FILTER_PARAM);
  const publishedFilter =
    role === 'tenant-user'
      ? 'published'
      : isCatalogPublishedFilter(publishedFilterParam)
        ? publishedFilterParam
        : undefined;

  const [tenantFiltersParam, toggleTenantFilter, clearTenantFilters] = useArrayPageFilter(
    TENANT_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );
  const tenantFilters = useMemo(
    () => (role === 'admin' ? tenantFiltersParam : []),
    [role, tenantFiltersParam],
  );

  const [viewType] = useViewType(`${CATALOG_ITEMS_VIEW_KEY}`);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const isFiltered = Boolean(
    (role !== 'tenant-user' && publishedFilter) || tenantFilters.length || searchFilter,
  );

  const CatalogItems = getCatalogItemRef(routeKind);

  const filterCriteria = useMemo(
    () =>
      buildCatalogListFilter({
        search: searchFilter,
        published: publishedFilter,
        tenants: tenantFilters,
      }),
    [publishedFilter, searchFilter, tenantFilters],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: isDataLoading,
    isPlaceholderData,
    error,
  } = useListResource<DescMessage, DescMessage>(CatalogItems, {
    filter: filterCriteria,
    limit: limit,
    offset,
  });

  const isLoading = isDataLoading || isPlaceholderData;
  const catalogList = isCatalogItemList(data) ? (data as CatalogItemListResultData) : undefined;
  const items = catalogList?.items ?? [];
  const total = catalogList?.total ?? 0;

  const shouldLoadResourceLookups =
    items.length > 0 && !isLoading && !error && (viewType === 'cards' || routeKind !== 'vm');

  const resourceLookups = useCatalogItemResourceLookups({
    enabled: shouldLoadResourceLookups,
  });

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  return (
    <Stack>
      <StackItem>
        <ListPageToolbar clearAllFilters={clearAllFilters}>
          <ToolbarContent>
            {role === 'admin' || role === 'tenant-admin' ? (
              <CatalogPublishedStatusFilter
                selected={publishedFilter}
                onChange={(value) => setPublishedFilterParam(value)}
                onClear={() => setPublishedFilterParam('')}
              />
            ) : null}
            {role === 'admin' ? (
              <CatalogTenantFilter
                selected={tenantFilters}
                onToggleTenant={toggleTenantFilter}
                onClearTenants={clearTenantFilters}
              />
            ) : null}
            <ToolbarFilter
              categoryName={t('Search')}
              labels={searchFilter ? [searchFilter] : undefined}
              deleteLabel={() => setSearchFilter('')}
            >
              <DebounceSearchInput
                placeholder={t('Search catalog items')}
                value={searchFilter}
                onChange={setSearchFilter}
                resetKey={searchResetKey}
                aria-label={t('Filter catalog by keyword')}
              />
            </ToolbarFilter>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                <ViewSwitcher pageKey={CATALOG_ITEMS_VIEW_KEY} />
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </ListPageToolbar>
      </StackItem>
      <StackItem>
        <ListPagePaginatedBody
          hidePagination={isLoading || !items?.length}
          itemCount={total}
          limit={limit}
          page={page}
          setPage={setPage}
          setLimit={setLimit}
          isLoading={isLoading}
          error={error}
        >
          {!items?.length ? (
            !isFiltered ? (
              <EmptyState titleText={t('No catalog items found')} headingLevel="h2">
                {enabledServices.length === 0 ? (
                  <EmptyStateBody>{t('No catalog services are enabled.')}</EmptyStateBody>
                ) : (
                  <EmptyStateBody>{t('No catalog items are available yet.')}</EmptyStateBody>
                )}
              </EmptyState>
            ) : (
              <EmptyState titleText={t('No catalog items match your filters')} headingLevel="h2">
                <EmptyStateBody>
                  {role === 'admin'
                    ? t('Try a different service, publish status, tenant, or search term.')
                    : t('Try a different service, publish status, or search term.')}
                </EmptyStateBody>
              </EmptyState>
            )
          ) : viewType === 'cards' ? (
            <Gallery hasGutter minWidths={{ default: '400px' }} maxWidths={{ default: '400px' }}>
              {items.map((item) => (
                <GalleryItem key={item.id}>
                  <CatalogItemCard item={item} resourceLookups={resourceLookups} />
                </GalleryItem>
              ))}
            </Gallery>
          ) : (
            <CatalogItemTable items={items} resourceLookups={resourceLookups} />
          )}
        </ListPagePaginatedBody>
      </StackItem>
    </Stack>
  );
};

export default CatalogPageBody;
