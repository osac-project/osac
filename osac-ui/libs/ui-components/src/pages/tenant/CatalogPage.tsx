import { useMemo, useState } from 'react';
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import {
  EmptyState,
  EmptyStateBody,
  Gallery,
  GalleryItem,
  Stack,
  StackItem,
  Toolbar,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';
import type { TFunction } from 'i18next';

import {
  BareMetalInstanceCatalogItems,
  ClusterCatalogItems,
  ComputeInstanceCatalogItems,
  ServiceTier,
} from '@osac/types';
import { Tenants } from '@osac/types/private';
import { useListResource } from '@osac/ui-components/api/use-resource';
import { type CatalogListFilterCriteria } from '@osac/ui-components/api/v1/catalog-item-list-filter';
import CatalogItemCard from '@osac/ui-components/components/catalog/CatalogItemCard';
import {
  type CatalogItemKind,
  catalogItemListPathForKind,
  isCatalogPublishedFilter,
} from '@osac/ui-components/components/catalog/catalogItemDisplay';
import { useCatalogItemResourceLookups } from '@osac/ui-components/components/catalog/catalogItemResourceLookups';
import CatalogItemTable from '@osac/ui-components/components/catalog/CatalogItemTable';
import CatalogPublishedStatusFilter from '@osac/ui-components/components/catalog/CatalogPublishedStatusFilter';
import CatalogServiceTierFilter from '@osac/ui-components/components/catalog/CatalogServiceTierFilter';
import CatalogTenantFilter from '@osac/ui-components/components/catalog/CatalogTenantFilter';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useCatalogItems } from '@osac/ui-components/hooks/use-catalog-items';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import type { ServiceWithMethod } from '@osac/ui-components/hooks/use-permissions';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';
import { UserRole } from '@osac/ui-components/shellTypes';

export const CATALOG_ITEMS_VIEW_KEY = 'catalog-items';

const getPageDescription = (t: TFunction, enabledServices: ServiceTier[], role: UserRole) => {
  const hasBareMetal = enabledServices.includes(ServiceTier.BMAAS);
  const hasClusters = enabledServices.includes(ServiceTier.CAAS);
  const hasVirtualMachines = enabledServices.includes(ServiceTier.VMAAS);

  if (hasVirtualMachines && hasClusters && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines, clusters, or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines, clusters, or bare metal machines from published offerings.',
    );
  }

  if (hasVirtualMachines && hasClusters) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines or clusters, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines or clusters from published offerings.',
    );
  }

  if (hasVirtualMachines && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across virtual machines or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch virtual machines or bare metal machines from published offerings.',
    );
  }

  if (hasClusters && hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates across clusters or bare metal machines, then attach them to tenants.',
      );
    }
    return t(
      'Browse catalog items and launch clusters or bare metal machines from published offerings.',
    );
  }

  if (hasVirtualMachines) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for virtual machines, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch virtual machines from published offerings.');
  }

  if (hasClusters) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for clusters, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch clusters from published offerings.');
  }

  if (hasBareMetal) {
    if (role === 'admin') {
      return t(
        'Create catalog items from master templates for bare metal machines, then attach them to tenants.',
      );
    }
    return t('Browse catalog items and launch bare metal machines from published offerings.');
  }

  if (role === 'admin') {
    return t('Create catalog items from master templates, then attach them to tenants.');
  }
  return t('Browse catalog items and launch them from published offerings.');
};

// Priority order for the default resource type when the URL has none selected.
const CATALOG_SERVICE_TIER_PRIORITY: ServiceTier[] = [
  ServiceTier.BMAAS,
  ServiceTier.CAAS,
  ServiceTier.VMAAS,
];

const catalogKindForServiceTier = (tier: ServiceTier): CatalogItemKind | undefined => {
  switch (tier) {
    case ServiceTier.BMAAS:
      return 'bm';
    case ServiceTier.CAAS:
      return 'cluster';
    case ServiceTier.VMAAS:
      return 'vm';
    default:
      return undefined;
  }
};

const catalogCreateLabelForKind = (kind: CatalogItemKind | undefined, t: TFunction): string => {
  if (!kind) {
    return t('Create catalog item');
  }

  switch (kind) {
    case 'bm':
      return t('Create bare metal catalog item');
    case 'cluster':
      return t('Create cluster catalog item');
    case 'vm':
      return t('Create VM catalog item');
  }
};

const catalogServiceForKind = (
  kind: CatalogItemKind | undefined,
): ServiceWithMethod<'create'> | undefined => {
  switch (kind) {
    case 'bm':
      return BareMetalInstanceCatalogItems;
    case 'cluster':
      return ClusterCatalogItems;
    case 'vm':
      return ComputeInstanceCatalogItems;
  }
};

const serviceTierForFilter = (filter?: string): ServiceTier | undefined => {
  switch (filter) {
    case 'bm':
      return ServiceTier.BMAAS;
    case 'vm':
      return ServiceTier.VMAAS;
    case 'cluster':
      return ServiceTier.CAAS;
    default:
      return undefined;
  }
};

const PUBLISHED_FILTER_PARAM = 'published';
const TENANT_FILTER_PARAM = 'tenant';

interface CatalogPageProps {
  routeKind?: CatalogItemKind;
}

const CatalogPage = ({ routeKind }: CatalogPageProps) => {
  const { enabledServices, role } = useSession();
  const { t } = useTranslation();
  const navigate = useNavigate();
  const location = useLocation();
  const [, setSearchParams] = useSearchParams();
  const [publishedFilterParam, setPublishedFilterParam] = usePageFilter(PUBLISHED_FILTER_PARAM);

  const [searchFilter, setSearchFilter] = usePageFilter(SEARCH_PARAM);
  const publishedFilter = isCatalogPublishedFilter(publishedFilterParam)
    ? publishedFilterParam
    : undefined;

  const {
    data: tenantsResponse,
    isLoading: tenantsLoading,
    error: tenantsError,
  } = useListResource(Tenants);

  const [tenantFiltersParam, toggleTenantFilter, clearTenantFilters] = useArrayPageFilter(
    TENANT_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );

  const tenantFilters = useMemo(
    () => (role === 'admin' ? tenantFiltersParam : []),
    [role, tenantFiltersParam],
  );

  const isFiltered = Boolean(publishedFilter || tenantFilters.length || searchFilter.trim());
  const [viewType] = useViewType(CATALOG_ITEMS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);

  const defaultKind = useMemo<CatalogItemKind | undefined>(() => {
    for (const tier of CATALOG_SERVICE_TIER_PRIORITY) {
      if (enabledServices.includes(tier)) {
        return catalogKindForServiceTier(tier);
      }
    }
    return undefined;
  }, [enabledServices]);

  // Kind routes are wrapped in ServiceRoute, so routeKind is enabled by
  // construction; defaultKind only picks enabled tiers.
  const selectedKind = routeKind ?? defaultKind;
  const selectedServiceTier = selectedKind ? serviceTierForFilter(selectedKind) : undefined;

  const filterCriteria = useMemo<CatalogListFilterCriteria>(
    () => ({
      search: searchFilter,
      published: publishedFilter,
      tenants: tenantFilters,
    }),
    [publishedFilter, searchFilter, tenantFilters],
  );

  const serviceTierFilter: ServiceTier[] = useMemo(
    () => (selectedServiceTier ? [selectedServiceTier] : []),
    [selectedServiceTier],
  );

  const { vms, bms, clusters, isLoading, error, hasSuccessfulQuery, typeCounts } = useCatalogItems(
    filterCriteria,
    serviceTierFilter,
    true,
  );

  const data =
    selectedServiceTier === ServiceTier.VMAAS
      ? vms
      : selectedServiceTier === ServiceTier.CAAS
        ? clusters
        : selectedServiceTier === ServiceTier.BMAAS
          ? bms
          : [];
  const selectedTotalItems =
    selectedServiceTier === undefined ? 0 : typeCounts[selectedServiceTier];

  const shouldLoadResourceLookups =
    data.length > 0 && !isLoading && !error && (viewType === 'cards' || selectedKind !== 'vm');

  const resourceLookups = useCatalogItemResourceLookups({
    enabled: shouldLoadResourceLookups,
  });

  const pageDescription = getPageDescription(t, enabledServices, role);

  const catalogCreateService = catalogServiceForKind(selectedKind);
  const canCreateCatalogItem =
    (role === 'admin' || role === 'tenant-admin') && !!catalogCreateService;

  // react-router's setSearchParams does not compose across synchronous calls;
  // each updater receives the render-captured params. Clear every filter in one
  // update so none of them is overwritten.
  const clearAllFilters = () => {
    setSearchResetKey((key) => key + 1);
    setSearchParams(
      (prev) => {
        const next = new URLSearchParams(prev);
        next.delete(PUBLISHED_FILTER_PARAM);
        next.delete(TENANT_FILTER_PARAM);
        next.delete(SEARCH_PARAM);
        return next;
      },
      { replace: true },
    );
  };

  return (
    <ListPage
      title={t('Catalog')}
      description={pageDescription}
      error={error}
      actions={
        canCreateCatalogItem ? (
          <CreateButton service={catalogCreateService} to={`/catalog/${selectedKind}/create`}>
            {catalogCreateLabelForKind(selectedKind, t)}
          </CreateButton>
        ) : null
      }
    >
      <Stack hasGutter>
        <StackItem>
          <Toolbar
            clearAllFilters={clearAllFilters}
            clearFiltersButtonText={t('Clear all filters')}
          >
            <ToolbarContent>
              <ToolbarItem>
                <CatalogServiceTierFilter
                  selected={selectedServiceTier}
                  typeCounts={typeCounts}
                  onSelect={(tier) => {
                    const kind = catalogKindForServiceTier(tier);
                    if (kind) {
                      const nextSearch = new URLSearchParams(location.search);
                      const search = nextSearch.toString();
                      navigate(`${catalogItemListPathForKind(kind)}${search ? `?${search}` : ''}`);
                    }
                  }}
                />
              </ToolbarItem>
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
                  tenants={tenantsResponse?.items ?? []}
                  isLoading={tenantsLoading}
                  loadError={tenantsError}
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
                  isDisabled={isLoading || !hasSuccessfulQuery}
                />
              </ToolbarFilter>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={CATALOG_ITEMS_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </Toolbar>
        </StackItem>
        <StackItem>
          <ListPageBody isLoading={isLoading} error={error}>
            {!data.length ? (
              selectedTotalItems === 0 && !isFiltered ? (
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
                {data.map((item) => (
                  <GalleryItem key={item.id}>
                    <CatalogItemCard item={item} resourceLookups={resourceLookups} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <CatalogItemTable items={data} resourceLookups={resourceLookups} />
            )}
          </ListPageBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default CatalogPage;
