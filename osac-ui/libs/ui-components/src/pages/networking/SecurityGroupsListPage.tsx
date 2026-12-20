import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router-dom';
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

import { SecurityGroup, SecurityGroups, type VirtualNetwork, VirtualNetworks } from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { useListAllResources, useListResource } from '@osac/ui-components/api/use-resource';
import {
  securityGroupsCreatePath,
  uniqueVirtualNetworkIds,
} from '@osac/ui-components/components/networking/security-group-list-utils';
import SecurityGroupCard from '@osac/ui-components/components/networking/SecurityGroupCard';
import { SecurityGroupsTable } from '@osac/ui-components/components/networking/SecurityGroupsTable';
import {
  VIRTUAL_NETWORK_FILTER_PARAM,
  buildNetworkingListFilter,
} from '@osac/ui-components/components/networking/virtual-network-list-utils';
import VirtualNetworkFilter from '@osac/ui-components/components/networking/VirtualNetworkFilter';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearListFilters } from '@osac/ui-components/hooks/use-clear-list-filters';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter.ts';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { useSession } from '@osac/ui-components/hooks/use-session';
import { useViewType } from '@osac/ui-components/hooks/use-view-type';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

const SECURITY_GROUPS_VIEW_KEY = 'security-groups';

export const SecurityGroupsListPage = () => {
  const { t } = useTranslation();
  const { projects, setProjects } = useSession();
  const navigate = useNavigate();
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [viewType] = useViewType(SECURITY_GROUPS_VIEW_KEY);
  const [searchResetKey, setSearchResetKey] = useState(0);
  const [virtualNetworkFilter, toggleVirtualNetwork, clearVirtualNetworks] = useArrayPageFilter(
    VIRTUAL_NETWORK_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );

  const projectFilter = useProjectFilterQuery<SecurityGroup>();

  const filter = useMemo(
    () => buildNetworkingListFilter(projectFilter, search.trim(), virtualNetworkFilter),
    [projectFilter, search, virtualNetworkFilter],
  );

  const { data, isLoading, error } = useListResource(SecurityGroups, { filter });

  const items = useMemo(() => data?.items ?? [], [data?.items]);

  // Names for the rows only need the networks the visible groups reference.
  const referencedNetworkIds = useMemo(() => uniqueVirtualNetworkIds(items), [items]);
  const { data: referencedNetworksData } = useListResource(
    VirtualNetworks,
    { filter: cel<VirtualNetwork>((b) => b.field('id').isIn(referencedNetworkIds)) },
    { enabled: referencedNetworkIds.length > 0 },
  );
  const virtualNetworksById = useMemo(
    () => new Map((referencedNetworksData?.items ?? []).map((vn) => [vn.id, vn])),
    [referencedNetworksData?.items],
  );

  // The filter offers every network, including ones with no visible group.
  const {
    data: filterNetworksData,
    isLoading: filterNetworksLoading,
    error: filterNetworksError,
  } = useListAllResources(VirtualNetworks);
  const filterVirtualNetworks = useMemo(
    () => filterNetworksData?.items ?? [],
    [filterNetworksData?.items],
  );

  const isFiltered = Boolean(projects.length || search.trim() || virtualNetworkFilter.length);
  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearListFilters({
    params: [VIRTUAL_NETWORK_FILTER_PARAM],
    onClear: () => {
      setSearchResetKey((key) => key + 1);
      setProjects([]);
    },
  });

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No security groups found')} headingLevel="h2">
      <EmptyStateBody>{t('No security groups are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No security groups match your filters')} headingLevel="h2">
      <EmptyStateBody>
        {t('Try a different project, virtual network, or search term.')}
      </EmptyStateBody>
    </EmptyState>
  );

  return (
    <>
      <ListPage
        title={t('Security groups')}
        description={t('Manage firewall rules for your virtual networks.')}
        error={error}
        actions={
          <CreateButton
            service={SecurityGroups}
            onClick={() =>
              navigate(
                securityGroupsCreatePath(
                  virtualNetworkFilter.length === 1 ? virtualNetworkFilter[0] : undefined,
                ),
              )
            }
          >
            {t('Create security group')}
          </CreateButton>
        }
      >
        <Stack hasGutter>
          <StackItem>
            <ListPageToolbar clearAllFilters={clearAllFilters}>
              <ToolbarContent>
                <ToolbarGroup>
                  <ProjectFilter />
                  <VirtualNetworkFilter
                    virtualNetworks={filterVirtualNetworks}
                    selected={virtualNetworkFilter}
                    onToggle={toggleVirtualNetwork}
                    onClear={clearVirtualNetworks}
                    isLoading={filterNetworksLoading}
                    loadError={filterNetworksError}
                  />
                  <ToolbarFilter
                    categoryName={t('Search')}
                    labels={search ? [search] : undefined}
                    deleteLabel={() => setSearch('')}
                  >
                    <DebounceSearchInput
                      placeholder={t('Search security groups')}
                      value={search}
                      onChange={(v) => setSearch(v)}
                      resetKey={searchResetKey}
                      aria-label={t('Search security groups')}
                    />
                  </ToolbarFilter>
                </ToolbarGroup>
                <ToolbarGroup align={{ default: 'alignEnd' }}>
                  <ToolbarItem>
                    <ViewSwitcher pageKey={SECURITY_GROUPS_VIEW_KEY} />
                  </ToolbarItem>
                </ToolbarGroup>
              </ToolbarContent>
            </ListPageToolbar>
          </StackItem>
          <StackItem>
            <ListPageBody isLoading={isLoading} error={error}>
              {showEmptyState ? (
                emptyState
              ) : viewType === 'cards' ? (
                <Gallery hasGutter minWidths={{ default: '300px' }} maxWidths={{ default: '1fr' }}>
                  {items.map((securityGroup) => (
                    <GalleryItem key={securityGroup.id}>
                      <SecurityGroupCard
                        securityGroup={securityGroup}
                        virtualNetworksById={virtualNetworksById}
                      />
                    </GalleryItem>
                  ))}
                </Gallery>
              ) : (
                <SecurityGroupsTable
                  securityGroups={items}
                  virtualNetworksById={virtualNetworksById}
                />
              )}
            </ListPageBody>
          </StackItem>
        </Stack>
      </ListPage>
    </>
  );
};
