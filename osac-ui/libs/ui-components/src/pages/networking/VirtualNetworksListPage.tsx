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

import { SecurityGroups, Subnets, VirtualNetworks } from '@osac/types';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import { useNatGateways, virtualNetworksScopeFilter } from '@osac/ui-components/api/v1/networking';
import {
  STATE_FILTER_PARAM,
  VIRTUAL_NETWORK_STATE_FILTER_TO_ENUM,
  type VirtualNetworkStateFilterValue,
  buildVirtualNetworkListFilter,
  isVirtualNetworkStateFilterValue,
} from '@osac/ui-components/components/networking/virtual-network-list-utils';
import VirtualNetworkCard from '@osac/ui-components/components/networking/VirtualNetworkCard';
import VirtualNetworkStateFilter from '@osac/ui-components/components/networking/VirtualNetworkStateFilter';
import VirtualNetworkTable from '@osac/ui-components/components/networking/VirtualNetworkTable';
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

import { VirtualNetworkCreateModal } from '../../components/networking/VirtualNetworkCreateModal';

const VIRTUAL_NETWORKS_VIEW_KEY = 'virtual-networks';

const FILTER_PARAMS = [STATE_FILTER_PARAM];

export const VirtualNetworksListPage = () => {
  const { t } = useTranslation();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [stateFilters, toggleStateFilter] = useArrayPageFilter<VirtualNetworkStateFilterValue>(
    STATE_FILTER_PARAM,
    isVirtualNetworkStateFilterValue,
  );
  const [viewType] = useViewType(VIRTUAL_NETWORKS_VIEW_KEY);
  const [isCreateModalOpen, setIsCreateModalOpen] = useState(false);

  const stateEnumValues = useMemo(
    () => stateFilters.map((value) => VIRTUAL_NETWORK_STATE_FILTER_TO_ENUM[value]),
    [stateFilters],
  );

  const filter = useMemo(
    () => buildVirtualNetworkListFilter(stateEnumValues, search.trim()),
    [stateEnumValues, search],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(VirtualNetworks, { filter, limit: limit, offset });
  const isLoading = dataLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const virtualIdsFilter = useMemo(() => {
    if (isLoading || error || !data?.items?.length) {
      return undefined;
    }
    return virtualNetworksScopeFilter(data.items.map((item) => item.id));
  }, [data?.items, error, isLoading]);

  const {
    data: subnetReply,
    isLoading: subnetsIsLoading,
    error: subnetsError,
    isPlaceholderData: subnetsPlaceholderData,
  } = useListAllResources(Subnets, virtualIdsFilter, { enabled: Boolean(virtualIdsFilter) });
  const subnetsLoading = subnetsIsLoading || subnetsPlaceholderData;

  const {
    data: securityGroupReply,
    isLoading: securityGroupsIsLoading,
    error: securityGroupsError,
    isPlaceholderData: securityGroupsPlaceholderData,
  } = useListAllResources(SecurityGroups, virtualIdsFilter, { enabled: Boolean(virtualIdsFilter) });
  const securityGroupsLoading = securityGroupsIsLoading || securityGroupsPlaceholderData;

  const {
    natGatewaysByVirtualNetworkId,
    isLoading: isLoadingNatGateways,
    error: natGatewaysError,
  } = useNatGateways();

  const subnetCountByVN = useMemo(
    () =>
      (subnetReply?.items ?? []).reduce(
        (acc, subnet) => {
          const vnId = subnet.spec?.virtualNetwork?.id;
          if (vnId) {
            acc[vnId] = (acc[vnId] || 0) + 1;
          }
          return acc;
        },
        {} as Record<string, number>,
      ),
    [subnetReply],
  );

  const securityGroupCountByVN = useMemo(
    () =>
      (securityGroupReply?.items ?? []).reduce(
        (acc, securityGroup) => {
          const vnId = securityGroup.spec?.virtualNetwork?.id;
          if (vnId) {
            acc[vnId] = (acc[vnId] || 0) + 1;
          }
          return acc;
        },
        {} as Record<string, number>,
      ),
    [securityGroupReply],
  );

  const items = data?.items ?? [];

  const isFiltered = Boolean(search.trim() || stateEnumValues.length);
  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No virtual networks found')} headingLevel="h2">
      <EmptyStateBody>{t('No virtual networks are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No virtual networks match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different state or search term.')}{' '}
        <Button variant="link" isInline onClick={clearAllFilters}>
          {t('Clear all filters')}
        </Button>
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <>
      <ListPage
        title={t('Virtual networks')}
        description={t('Virtual networks your tenant uses for workloads and catalog networking.')}
        error={error}
        actions={
          <CreateButton service={VirtualNetworks} onClick={() => setIsCreateModalOpen(true)}>
            {t('Create virtual network')}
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
                    <VirtualNetworkStateFilter
                      stateFilters={stateFilters}
                      onToggle={toggleStateFilter}
                    />
                    <ToolbarItem>
                      <DebounceSearchInput
                        placeholder={t('Search virtual networks')}
                        value={search}
                        resetKey={searchResetKey}
                        onChange={setSearch}
                        aria-label={t('Search virtual networks')}
                      />
                    </ToolbarItem>
                  </ToolbarGroup>
                  <ToolbarGroup align={{ default: 'alignEnd' }}>
                    <ToolbarItem>
                      <ViewSwitcher pageKey={VIRTUAL_NETWORKS_VIEW_KEY} />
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
                  {items.map((vn) => (
                    <GalleryItem key={vn.id}>
                      <VirtualNetworkCard
                        virtualNetwork={vn}
                        subnetCount={subnetCountByVN[vn.id] || 0}
                        subnetsLoading={subnetsLoading}
                        subnetsError={subnetsError}
                        securityGroupCount={securityGroupCountByVN[vn.id] || 0}
                        securityGroupsLoading={securityGroupsLoading}
                        securityGroupsError={securityGroupsError}
                        natGatewayWithAddress={natGatewaysByVirtualNetworkId[vn.id]}
                        natGatewaysLoading={isLoadingNatGateways}
                        natGatewaysError={natGatewaysError}
                      />
                    </GalleryItem>
                  ))}
                </Gallery>
              ) : (
                <VirtualNetworkTable
                  virtualNetworks={items}
                  subnetCountByVirtualNetworkId={subnetCountByVN}
                  subnetsLoading={subnetsLoading}
                  subnetsError={subnetsError}
                  securityGroupCountByVirtualNetworkId={securityGroupCountByVN}
                  securityGroupsLoading={securityGroupsLoading}
                  securityGroupsError={securityGroupsError}
                  natGatewaysByVirtualNetworkId={natGatewaysByVirtualNetworkId}
                  natGatewaysLoading={isLoadingNatGateways}
                  natGatewaysError={natGatewaysError}
                />
              )}
            </ListPagePaginatedBody>
          </StackItem>
        </Stack>
      </ListPage>

      {isCreateModalOpen && (
        <VirtualNetworkCreateModal onClose={() => setIsCreateModalOpen(false)} />
      )}
    </>
  );
};
