import { useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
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

import { ExternalIPs, type NATGateway, NATGateways, VirtualNetworks } from '@osac/types';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import { uniqueIds } from '@osac/ui-components/components/ExternalIp/external-ip-data';
import {
  buildExternalIpsById,
  externalIpIdsFilter,
} from '@osac/ui-components/components/networking/networking';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  NAT_GATEWAYS_CREATE_PATH,
  buildNatGatewayListFilter,
} from '../../components/networking/nat-gateway-list-utils';
import NatGatewayListCard from '../../components/networking/NatGatewayListCard';
import NatGatewaysTable from '../../components/networking/NatGatewaysTable';
import { VIRTUAL_NETWORK_FILTER_PARAM } from '../../components/networking/virtual-network-list-utils';
import VirtualNetworkFilter from '../../components/networking/VirtualNetworkFilter';

const NAT_GATEWAYS_VIEW_KEY = 'nat-gateways';

const NatGatewaysListPage = () => {
  const { t } = useTranslation();
  const { projects, setProjects } = useSession();
  const [, setSearchParams] = useSearchParams();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [virtualNetworkFilter, toggleVirtualNetwork, clearVirtualNetworks] = useArrayPageFilter(
    VIRTUAL_NETWORK_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );

  const projectFilter = useProjectFilterQuery<NATGateway>();

  // The network filter offers the first page of networks, like the other
  // networking list pages' filters.
  const {
    data: virtualNetworksData,
    isLoading: virtualNetworksLoading,
    error: virtualNetworksError,
  } = useListResource(VirtualNetworks, {});
  const virtualNetworks = useMemo(
    () => virtualNetworksData?.items ?? [],
    [virtualNetworksData?.items],
  );
  const virtualNetworksById = useMemo(
    () => new Map(virtualNetworks.map((network) => [network.id, network])),
    [virtualNetworks],
  );

  const filter = useMemo(
    () => buildNatGatewayListFilter(projectFilter, search.trim(), virtualNetworkFilter),
    [projectFilter, search, virtualNetworkFilter],
  );

  const {
    data,
    isLoading: gatewaysLoading,
    isPlaceholderData,
    error,
  } = useListAllResources(NATGateways, filter);
  const isLoading = gatewaysLoading || isPlaceholderData;
  const items = useMemo(() => data?.items ?? [], [data?.items]);

  // NAT gateways reference their External IP by ID; join the addresses.
  const externalIpIds = useMemo(
    () => uniqueIds(items.map((natGateway) => natGateway.spec?.externalIp?.id)),
    [items],
  );
  const externalIpsQuery = useListResource(
    ExternalIPs,
    externalIpIds.length > 0
      ? { filter: externalIpIdsFilter(externalIpIds), limit: externalIpIds.length }
      : {},
    { enabled: externalIpIds.length > 0 },
  );
  const externalIpsById = useMemo(
    () => buildExternalIpsById(externalIpsQuery.data?.items ?? []),
    [externalIpsQuery.data?.items],
  );

  const isFiltered = Boolean(search || projects.length || virtualNetworkFilter.length);
  // A failed address join must not masquerade as empty addresses: surface it
  // like a gateway-list failure instead of rendering rows with dashes.
  const loadError = error ?? externalIpsQuery.error ?? undefined;
  const showEmptyState = !isLoading && !loadError && items.length === 0;

  const clearAllFilters = () => {
    setSearchResetKey((key) => key + 1);
    setProjects([]);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(VIRTUAL_NETWORK_FILTER_PARAM);
          return next;
        },
        { replace: true },
      );
    });
  };

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No NAT gateways found')} headingLevel="h2">
      <EmptyStateBody>{t('No NAT gateways are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No NAT gateways match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, virtual network, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  const [viewType] = useViewType(NAT_GATEWAYS_VIEW_KEY);

  return (
    <ListPage
      title={t('NAT gateways')}
      description={t(
        'Gives workloads in the virtual network outbound access to destinations outside it, through external IP.',
      )}
      error={loadError}
      actions={
        <CreateButton service={NATGateways} to={NAT_GATEWAYS_CREATE_PATH}>
          {t('Create NAT gateway')}
        </CreateButton>
      }
    >
      <Stack hasGutter>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarGroup>
                <ToolbarItem>
                  <ProjectFilter />
                </ToolbarItem>
                <VirtualNetworkFilter
                  virtualNetworks={virtualNetworks}
                  selected={virtualNetworkFilter}
                  onToggle={toggleVirtualNetwork}
                  onClear={clearVirtualNetworks}
                  isLoading={virtualNetworksLoading}
                  loadError={virtualNetworksError}
                />
                <ToolbarFilter
                  categoryName={t('Search')}
                  labels={search ? [search] : undefined}
                  deleteLabel={() => setSearch('')}
                >
                  <DebounceSearchInput
                    placeholder={t('Search NAT gateways')}
                    value={search}
                    onChange={(value) => setSearch(value)}
                    resetKey={searchResetKey}
                    aria-label={t('Search NAT gateways')}
                  />
                </ToolbarFilter>
              </ToolbarGroup>
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={NAT_GATEWAYS_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </ListPageToolbar>
        </StackItem>
        <StackItem>
          <ListPageBody isLoading={isLoading} error={loadError}>
            {showEmptyState ? (
              emptyState
            ) : viewType === 'cards' ? (
              <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                {items.map((natGateway) => (
                  <GalleryItem key={natGateway.id}>
                    <NatGatewayListCard
                      natGateway={natGateway}
                      network={virtualNetworksById.get(natGateway.spec?.virtualNetwork?.id ?? '')}
                      externalIpsById={externalIpsById}
                    />
                  </GalleryItem>
                ))}
              </Gallery>
            ) : (
              <NatGatewaysTable
                natGateways={items}
                networksById={virtualNetworksById}
                externalIpsById={externalIpsById}
              />
            )}
          </ListPageBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};

export default NatGatewaysListPage;
