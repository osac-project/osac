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
  SECURITY_GROUPS_LIST_PATH,
  buildSecurityGroupListFilter,
  uniqueVirtualNetworkIds,
} from '@osac/ui-components/components/networking/security-group-list-utils';
import SecurityGroupCard from '@osac/ui-components/components/networking/SecurityGroupCard';
import { SecurityGroupsTable } from '@osac/ui-components/components/networking/SecurityGroupsTable';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPagePaginatedBody from '@osac/ui-components/components/Page/ListPagePaginatedBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import { useClearAllFilters } from '@osac/ui-components/hooks/use-clear-all-filters';
import { SEARCH_PARAM, usePageFilter } from '@osac/ui-components/hooks/use-page-filter.ts';
import { usePaginationParams } from '@osac/ui-components/hooks/use-pagination-params';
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

  const projectFilter = useProjectFilterQuery<SecurityGroup>();

  const filter = useMemo(
    () => buildSecurityGroupListFilter(projectFilter, search.trim()),
    [projectFilter, search],
  );

  const { page, limit, setPage, setLimit, offset } = usePaginationParams();

  const {
    data,
    isLoading: dataLoading,
    isPlaceholderData,
    error,
  } = useListResource(SecurityGroups, { filter, limit, offset });

  const items = useMemo(() => data?.items ?? [], [data?.items]);
  const isLoading = dataLoading || isPlaceholderData;
  const total = data?.total ?? 0;

  const virtualNetworkIds = useMemo(() => uniqueVirtualNetworkIds(items), [items]);

  const { data: virtualNetworksData } = useListAllResources(
    VirtualNetworks,
    cel<VirtualNetwork>((vnFilter) => vnFilter.field('id').isIn(virtualNetworkIds)),
    { enabled: virtualNetworkIds.length > 0 },
  );

  const virtualNetworksById = useMemo(
    () => new Map((virtualNetworksData?.items ?? []).map((vn) => [vn.id, vn])),
    [virtualNetworksData?.items],
  );

  const isFiltered = Boolean(projects.length || search.trim());
  const showEmptyState = !isLoading && !error && items.length === 0;

  const clearAllFilters = useClearAllFilters([], setSearchResetKey, setProjects);

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No security groups found')} headingLevel="h2">
      <EmptyStateBody>{t('No security groups are available yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No security groups match your filters')} headingLevel="h2">
      <EmptyStateBody>{t('Try a different project or search term.')}</EmptyStateBody>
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
            onClick={() => navigate(`${SECURITY_GROUPS_LIST_PATH}/create`)}
          >
            {t('Create security group')}
          </CreateButton>
        }
      >
        <Stack>
          <StackItem>
            <ListPageToolbar clearAllFilters={clearAllFilters}>
              <ToolbarContent>
                <ToolbarGroup>
                  <ProjectFilter />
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
            </ListPagePaginatedBody>
          </StackItem>
        </Stack>
      </ListPage>
    </>
  );
};
