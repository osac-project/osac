import { useMemo, useState } from 'react';
import type { DescMessage } from '@bufbuild/protobuf';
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

import { useListResource } from '@osac/ui-components/api/use-resource';
import { buildCatalogListFilter } from '@osac/ui-components/api/v1/catalog-item-list-filter';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import { SEARCH_PARAM, usePageFilter } from '@osac/ui-components/hooks/use-page-filter';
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
  const [publishedFilterParam, setPublishedFilter] = usePageFilter(PUBLISHED_FILTER_PARAM);
  const [tenantFilterParam, setTenantFilter] = usePageFilter(TENANT_FILTER_PARAM);
  const tenantFilter = role === 'admin' ? tenantFilterParam : undefined;

  const [searchFilter, setSearchFilter] = usePageFilter(SEARCH_PARAM);
  const publishedFilter =
    role === 'tenant-user'
      ? 'published'
      : isCatalogPublishedFilter(publishedFilterParam)
        ? publishedFilterParam
        : undefined;
  const [viewType] = useViewType(`${CATALOG_ITEMS_VIEW_KEY}`);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const isFiltered = Boolean(
    (role !== 'tenant-user' && publishedFilter) || tenantFilter || searchFilter,
  );

  const CatalogItems = getCatalogItemRef(routeKind);

  const filterCriteria = useMemo(
    () =>
      buildCatalogListFilter({
        search: searchFilter,
        published: publishedFilter,
        tenant: tenantFilter,
      }),
    [publishedFilter, searchFilter, tenantFilter],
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
        <Toolbar clearAllFilters={clearAllFilters}>
          <ToolbarContent>
            {role === 'admin' || role === 'tenant-admin' ? (
              <ToolbarItem>
                <CatalogPublishedStatusFilter
                  selected={publishedFilter}
                  onChange={(value) => setPublishedFilter(value ?? '')}
                />
              </ToolbarItem>
            ) : null}
            {role === 'admin' ? (
              <ToolbarItem>
                <CatalogTenantFilter
                  selected={tenantFilter}
                  onChange={(value) => setTenantFilter(value ?? '')}
                />
              </ToolbarItem>
            ) : null}
            <ToolbarItem>
              <DebounceSearchInput
                placeholder={t('Search catalog items')}
                value={searchFilter}
                onChange={setSearchFilter}
                resetKey={searchResetKey}
                aria-label={t('Filter catalog by keyword')}
              />
            </ToolbarItem>
            <ToolbarGroup align={{ default: 'alignEnd' }}>
              <ToolbarItem>
                <ViewSwitcher pageKey={CATALOG_ITEMS_VIEW_KEY} />
              </ToolbarItem>
            </ToolbarGroup>
          </ToolbarContent>
        </Toolbar>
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
                    : t('Try a different service, publish status, or search term.')}{' '}
                  <Button variant="link" isInline onClick={clearAllFilters}>
                    {t('Clear all filters')}
                  </Button>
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
