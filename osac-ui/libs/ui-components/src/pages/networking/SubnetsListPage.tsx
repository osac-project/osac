import { useMemo, useState } from 'react';
import {
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
} from '@patternfly/react-core';

import { type Subnet, Subnets, VirtualNetworks } from '@osac/types';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter.ts';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import {
  SUBNETS_CREATE_PATH,
  VIRTUAL_NETWORK_FILTER_PARAM,
  buildSubnetListFilter,
} from '../../components/networking/subnet-list-utils';
import SubnetActionsMenu from '../../components/networking/SubnetActionsMenu';
import { SubnetsTable } from '../../components/networking/SubnetsTable';
import VirtualNetworkFilter from '../../components/networking/VirtualNetworkFilter';

const FILTER_PARAMS = [VIRTUAL_NETWORK_FILTER_PARAM];

export const SubnetsListPage = () => {
  const { t } = useTranslation();
  const { projects, setProjects } = useSession();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [virtualNetworkFilter, toggleVirtualNetwork, clearVirtualNetworks] = useArrayPageFilter(
    VIRTUAL_NETWORK_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );

  const projectFilter = useProjectFilterQuery<Subnet>();

  // The network filter offers every network, including ones with no visible subnet.
  const {
    data: virtualNetworksData,
    isLoading: virtualNetworksLoading,
    error: virtualNetworksError,
  } = useListAllResources(VirtualNetworks);
  const virtualNetworks = useMemo(
    () => virtualNetworksData?.items ?? [],
    [virtualNetworksData?.items],
  );
  const virtualNetworksById = useMemo(
    () => new Map(virtualNetworks.map((network) => [network.id, network])),
    [virtualNetworks],
  );

  const filter = useMemo(
    () => buildSubnetListFilter(projectFilter, search.trim(), virtualNetworkFilter),
    [projectFilter, search, virtualNetworkFilter],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(Subnets, { filter, limit: limit, offset });

  const items = useMemo(() => data?.items ?? [], [data?.items]);
  const isLoading = dataLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const isFiltered = Boolean(projects.length || search.trim() || virtualNetworkFilter.length);
  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearAllFilters(FILTER_PARAMS, setSearchResetKey, setProjects);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No subnets found')} headingLevel="h2">
      <EmptyStateBody>{t('No subnets are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No subnets match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, virtual network, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <ListPage
      title={t('Subnets')}
      description={t('Address ranges inside virtual networks.')}
      error={error}
      actions={
        <CreateButton service={Subnets} to={SUBNETS_CREATE_PATH}>
          {t('Create subnet')}
        </CreateButton>
      }
    >
      <Stack>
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
                    placeholder={t('Search subnets by name')}
                    value={search}
                    onChange={(value) => setSearch(value)}
                    resetKey={searchResetKey}
                    aria-label={t('Search subnets by name')}
                  />
                </ToolbarFilter>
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
            ) : (
              <SubnetsTable
                subnets={items}
                virtualNetworksById={virtualNetworksById}
                renderActions={(subnet: Subnet) => <SubnetActionsMenu subnet={subnet} />}
              />
            )}
          </ListPagePaginatedBody>
        </StackItem>
      </Stack>
    </ListPage>
  );
};
