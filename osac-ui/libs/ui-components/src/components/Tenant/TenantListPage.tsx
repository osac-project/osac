import { useState } from 'react';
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

import { Tenants } from '@osac/types/private';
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
} from '@osac/ui-components/hooks/use-page-filter.ts';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import TenantCard from './TenantCard';
import TenantSetupFilter from './TenantSetupFilter';
import TenantStateFilter from './TenantStateFilter';
import TenantTable from './TenantTable';
import { useTenantBilling } from './useTenantBilling';
import {
  SETUP_FILTER_PARAM,
  STATE_FILTER_PARAM,
  TENANT_STATE_FILTER_TO_ENUM,
  type TenantSetupFilterValue,
  type TenantStateFilterValue,
  buildTenantListFilter,
  getTenantSetupLabels,
  getTenantStateLabels,
  isTenantSetupFilterValue,
  isTenantStateFilterValue,
} from './utils';
import BillingProviderUnavailableAlert from '../Billing/BillingProviderUnavailableAlert';

const TENANTS_VIEW_KEY = 'tenants';

const FILTER_PARAMS = [STATE_FILTER_PARAM, SETUP_FILTER_PARAM];

const TenantListPage = () => {
  const { t } = useTranslation();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [stateFilters, toggleStateFilter, clearStateFilter] =
    useArrayPageFilter<TenantStateFilterValue>(STATE_FILTER_PARAM, isTenantStateFilterValue);
  const [setupFilters, toggleSetupFilter, clearSetupFilter] =
    useArrayPageFilter<TenantSetupFilterValue>(SETUP_FILTER_PARAM, isTenantSetupFilterValue);
  const [viewType] = useViewType(TENANTS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const hasBillingDependentFilters = setupFilters.some(
    (value) => value === 'ready' || value === 'needs-billing',
  );
  const setupBilling = useTenantBilling(undefined, {
    includeSetupFilterAssignments: hasBillingDependentFilters,
  });
  const stateLabels = getTenantStateLabels(t);
  const setupLabels = getTenantSetupLabels(t);
  const activeFilterLabels = [
    ...stateFilters.map((value) => stateLabels[TENANT_STATE_FILTER_TO_ENUM[value]]),
    ...setupFilters.map((value) => setupLabels[value]),
    ...(search.trim() ? [`${t('Search tenants')}: ${search.trim()}`] : []),
  ];

  const filter = buildTenantListFilter({
    stateFilters,
    setupFilters,
    nameSearch: search.trim(),
    billing: setupBilling,
    t,
  });

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Tenants, { filter, limit: limit, offset });

  const items = data?.items ?? [];
  const billing = useTenantBilling(undefined, { tenantIds: items.map((tenant) => tenant.id) });
  const isBillingLoading = setupBilling.isLoading || setupBilling.providerStatusIsLoading;
  const isLoading =
    dataLoading || isPlaceholderData || (hasBillingDependentFilters && isBillingLoading);
  const pageError = error ?? (hasBillingDependentFilters ? setupBilling.listError : undefined);
  const total = data?.total ?? 0;

  const isFiltered = Boolean(search || stateFilters.length || setupFilters.length);

  const showEmptyState = !isLoading && !pageError && items.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No tenants found')} headingLevel="h2">
      <EmptyStateBody>{t('No tenants are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No tenants match your filters')} headingLevel="h2">
      <EmptyStateBody>
        <Stack hasGutter>
          <StackItem>{t('Try a different status, setup state, or search term.')}</StackItem>
          {activeFilterLabels.length > 0 && <StackItem>{activeFilterLabels.join(', ')}</StackItem>}
        </Stack>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Tenants')}
      description={t('Manage tenants for this cloud platform.')}
      error={pageError}
      actions={
        <CreateButton service={Tenants} to="/admin/tenants/create">
          {t('Register tenant')}
        </CreateButton>
      }
    >
      <Stack>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarGroup>
                <TenantStateFilter
                  stateFilters={stateFilters}
                  onToggle={toggleStateFilter}
                  onClear={clearStateFilter}
                />
                <TenantSetupFilter
                  setupFilters={setupFilters}
                  onToggle={toggleSetupFilter}
                  onClear={clearSetupFilter}
                  showBillingOption={setupBilling.configured}
                  isBillingOptionDisabled={
                    setupBilling.providerStatusIsLoading || setupBilling.isLoading
                  }
                />
                <ToolbarFilter
                  categoryName={t('Search')}
                  labels={search ? [search] : undefined}
                  deleteLabel={() => setSearch('')}
                >
                  <DebounceSearchInput
                    placeholder={t('Search tenants')}
                    value={search}
                    onChange={(v) => setSearch(v)}
                    resetKey={searchResetKey}
                    aria-label={t('Search tenants')}
                  />
                </ToolbarFilter>
              </ToolbarGroup>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={TENANTS_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </ListPageToolbar>
        </StackItem>
        {billing.isProviderUnavailable && (
          <StackItem>
            <BillingProviderUnavailableAlert />
          </StackItem>
        )}
        <StackItem>
          <ListPagePaginatedBody
            hidePagination={dataLoading || showEmptyState}
            itemCount={total}
            limit={limit}
            page={page}
            setPage={setPage}
            setLimit={setLimit}
            isLoading={isLoading}
            error={pageError}
          >
            {showEmptyState ? (
              emptyState
            ) : viewType === 'cards' ? (
              <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                {items.map((tenant) => (
                  <GalleryItem key={tenant.id}>
                    <TenantCard tenant={tenant} billing={billing} />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <TenantTable tenants={items} billing={billing} />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantListPage;
