import { useState } from 'react';
import { useSearchParams } from 'react-router-dom';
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

import { Tenants } from '@osac/types/private';
import { useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import {
  SEARCH_PARAM,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter.ts';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import TenantCard from './TenantCard';
import TenantSetupFilter from './TenantSetupFilter';
import TenantStateFilter from './TenantStateFilter';
import TenantTable from './TenantTable';
import { useTenantBilling } from './useTenantBilling';
import {
  SETUP_FILTER_PARAM,
  STATUS_FILTER_PARAM,
  type TenantSetupFilterValue,
  type TenantStatusFilterValue,
  buildTenantListFilter,
  getTenantSetupLabels,
  getTenantStatusLabels,
  isTenantSetupFilterValue,
  isTenantStatusFilterValue,
} from './utils';
import BillingProviderUnavailableAlert from '../Billing/BillingProviderUnavailableAlert';

const TENANTS_VIEW_KEY = 'tenants';

const TenantListPage = () => {
  const { t } = useTranslation();
  const [, setSearchParams] = useSearchParams();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [statusFilters, toggleStatusFilter] = useArrayPageFilter<TenantStatusFilterValue>(
    STATUS_FILTER_PARAM,
    isTenantStatusFilterValue,
  );
  const [setupFilters, toggleSetupFilter] = useArrayPageFilter<TenantSetupFilterValue>(
    SETUP_FILTER_PARAM,
    isTenantSetupFilterValue,
  );
  const [viewType] = useViewType(TENANTS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const billing = useTenantBilling();
  const statusLabels = getTenantStatusLabels(t);
  const setupLabels = getTenantSetupLabels(t);
  const activeFilterLabels = [
    ...statusFilters.map((value) => statusLabels[value]),
    ...setupFilters.map((value) => setupLabels[value]),
    ...(search.trim() ? [`${t('Search tenants')}: ${search.trim()}`] : []),
  ];

  const filter = buildTenantListFilter({
    statusFilters,
    setupFilters,
    nameSearch: search.trim(),
    billing,
  });

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Tenants, { filter });

  const items = data?.items ?? [];
  const hasBillingDependentFilters =
    statusFilters.length > 0 ||
    setupFilters.some((value) => value === 'ready' || value === 'needs-billing');
  const isBillingLoading = billing.isLoading || billing.providerStatusIsLoading;
  const isLoading =
    dataLoading || isPlaceholderData || (hasBillingDependentFilters && isBillingLoading);

  const isFiltered = Boolean(search || statusFilters.length || setupFilters.length);

  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = () => {
    setSearchResetKey((key) => key + 1);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(STATUS_FILTER_PARAM);
          next.delete(SETUP_FILTER_PARAM);
          return next;
        },
        { replace: true },
      );
    });
  };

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
          <StackItem>
            <Button variant="link" isInline onClick={clearAllFilters}>
              {t('Clear all filters')}
            </Button>
          </StackItem>
        </Stack>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Tenants')}
      description={t('Manage tenants for this cloud platform.')}
      error={error}
      actions={
        <CreateButton service={Tenants} to="/admin/tenants/create">
          {t('Register tenant')}
        </CreateButton>
      }
    >
      <Stack hasGutter>
        <StackItem>
          <ListPageToolbar
            isFiltered={isFiltered}
            onClearAllFilters={showEmptyState ? undefined : clearAllFilters}
          >
            <Toolbar>
              <ToolbarContent>
                <ToolbarGroup>
                  <TenantStateFilter statusFilters={statusFilters} onToggle={toggleStatusFilter} />
                  <TenantSetupFilter
                    setupFilters={setupFilters}
                    onToggle={toggleSetupFilter}
                    showBillingOption={billing.configured}
                    isBillingOptionDisabled={billing.providerStatusIsLoading || billing.isLoading}
                  />
                  <ToolbarItem>
                    <DebounceSearchInput
                      placeholder={t('Search tenants')}
                      value={search}
                      onChange={(v) => setSearch(v)}
                      resetKey={searchResetKey}
                      aria-label={t('Search tenants')}
                    />
                  </ToolbarItem>
                </ToolbarGroup>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={TENANTS_VIEW_KEY} />
                  </ToolbarItem>
                </ToolbarGroup>
              </ToolbarContent>
            </Toolbar>
          </ListPageToolbar>
        </StackItem>
        {billing.isProviderUnavailable && (
          <StackItem>
            <BillingProviderUnavailableAlert />
          </StackItem>
        )}
        <StackItem>
          <ListPageBody isLoading={isLoading} error={error}>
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
          </ListPageBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default TenantListPage;
