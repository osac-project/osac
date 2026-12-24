import { useCallback, useMemo, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import {
  Checkbox,
  EmptyState,
  EmptyStateBody,
  Stack,
  StackItem,
  ToolbarContent,
  ToolbarFilter,
  ToolbarGroup,
  ToolbarItem,
  ToolbarToggleGroup,
} from '@patternfly/react-core';
import RhUiFilterFillIcon from '@patternfly/react-icons/dist/esm/icons/rh-ui-filter-fill-icon';

import {
  type Cluster,
  ClusterCatalogItems,
  type ClusterVersion,
  ClusterVersions,
  Clusters,
} from '@osac/types';
import { type CelFilter } from '@osac/ui-components/api/cel';
import { useListAllResources } from '@osac/ui-components/api/use-resource';
import { CLUSTER_VERSION_ALL_STATES_LIST_FILTER } from '@osac/ui-components/components/Cluster/cluster-versions';
import ListPage from '@osac/ui-components/components/Page/ListPage';
import ListPageBody from '@osac/ui-components/components/Page/ListPageBody';
import ListPageToolbar from '@osac/ui-components/components/Page/ListPageToolbar';
import ProjectFilter from '@osac/ui-components/components/Page/ProjectFilter';
import CreateButton from '@osac/ui-components/components/Primitives/CreateButton.tsx';
import DebounceSearchInput from '@osac/ui-components/components/Primitives/DebounceSearchInput';
import ViewSwitcher from '@osac/ui-components/components/Primitives/ViewSwitcher';
import QueryErrorState from '@osac/ui-components/components/Resource/QueryErrorState';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import {
  SEARCH_PARAM,
  isNonEmptyArrayPageFilterValue,
  useArrayPageFilter,
  usePageFilter,
} from '@osac/ui-components/hooks/use-page-filter';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';
import { useProjectFilterQuery } from '@osac/ui-components/hooks/use-project-filter-query';
import { PROJECT_FILTER_PARAM, useSession } from '@osac/ui-components/hooks/use-session';
import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { buildClusterListFilter } from './ListPage/cluster-list-filter';
import { isClusterStatusFilter } from './ListPage/clusterDisplay';
import ClusterListResults from './ListPage/ClusterListResults';
import ClusterStatusFilter from './ListPage/ClusterStatusFilter';
import ClusterVersionFilter from './ListPage/ClusterVersionFilter';

const STATUS_FILTER_PARAM = 'status';
const CLUSTER_VERSION_FILTER_PARAM = 'clusterVersion';

const OPERATOR_FAILURES_PARAM = 'operatorFailures';

const CLUSTERS_LIST_VIEW_KEY = 'clusters-list';

export const ClustersPage = ({ readOnly = false }: { readOnly?: boolean }) => {
  const { t } = useTranslation();
  const [, setSearchParams] = useSearchParams();
  const { projects, setProjects, role, tenantId } = useSession();
  const {
    allowed,
    isLoading: checkingAccess,
    error: accessError,
  } = usePermissions(Clusters, 'list');
  const scopeToCatalog = role === 'tenant-admin';
  const canInspect = readOnly || scopeToCatalog;
  const catalog = useListAllResources(ClusterCatalogItems, undefined, {
    enabled: allowed && scopeToCatalog && Boolean(tenantId),
    refetchInterval: 60_000,
  });
  const [search, setSearch] = usePageFilter(SEARCH_PARAM);
  const [statusFilters, toggleStatusFilter, clearStatusFilters] = useArrayPageFilter(
    STATUS_FILTER_PARAM,
    isClusterStatusFilter,
  );

  const [operatorFailures, setOperatorFailures] = usePageFilter(OPERATOR_FAILURES_PARAM);
  const operatorFailuresOnly = canInspect && operatorFailures === 'true';
  const [searchResetKey, setSearchResetKey] = useState(0);

  const {
    data: clusterVersionReply,
    error: versionLoadError,
    isLoading: versionsLoading,
    refetch: refetchVersions,
  } = useListAllResources(ClusterVersions, CLUSTER_VERSION_ALL_STATES_LIST_FILTER, {
    enabled: allowed,
  });
  const clusterVersions = useMemo(() => clusterVersionReply?.items ?? [], [clusterVersionReply]);

  const [versionFilterParams, toggleVersionFilter, clearVersionFilter] = useArrayPageFilter(
    CLUSTER_VERSION_FILTER_PARAM,
    isNonEmptyArrayPageFilterValue,
  );
  const hasVersionFilter = versionFilterParams.length > 0;

  const observedVersions = useMemo(() => {
    if (!hasVersionFilter) {
      return undefined;
    }
    const versions: string[] = [];
    for (const name of versionFilterParams) {
      const version = clusterVersions.find((item) => item.metadata?.name === name)?.spec?.version;
      if (version) {
        versions.push(version);
      }
    }
    return versions;
  }, [clusterVersions, hasVersionFilter, versionFilterParams]);

  const projectFilter = useProjectFilterQuery<Cluster>();

  const listFilter = useMemo(
    (): CelFilter<Cluster> | undefined =>
      buildClusterListFilter(projectFilter, {
        search,
        status: statusFilters,
        observedVersions,
        operatorFailuresOnly,
        tenant: scopeToCatalog ? tenantId : undefined,
        catalogItemIds: scopeToCatalog
          ? (catalog.data?.items ?? []).map(({ id }) => id)
          : undefined,
      }),
    [
      catalog.data,
      observedVersions,
      operatorFailuresOnly,
      projectFilter,
      scopeToCatalog,
      search,
      statusFilters,
      tenantId,
    ],
  );

  const pageError =
    accessError ||
    (scopeToCatalog ? catalog.error : undefined) ||
    (hasVersionFilter ? versionLoadError : undefined);
  const catalogLoading = scopeToCatalog && (catalog.isLoading || catalog.isPlaceholderData);
  const pageLoading = checkingAccess || catalogLoading || (hasVersionFilter && versionsLoading);

  const clusterVersionBySemver = useMemo(() => {
    const versionsBySemver = new Map<string, ClusterVersion>();
    for (const clusterVersion of clusterVersions) {
      const semver = clusterVersion.spec?.version;
      if (semver) {
        versionsBySemver.set(semver, clusterVersion);
      }
    }
    return versionsBySemver;
  }, [clusterVersions]);

  const resolveClusterVersion = useCallback(
    (cluster: Cluster): ClusterVersion | undefined => {
      const observedVersion = cluster.status?.observedVersion;
      if (!observedVersion) {
        return undefined;
      }
      return clusterVersionBySemver.get(observedVersion);
    },
    [clusterVersionBySemver],
  );

  const isFiltered = Boolean(
    search.trim() ||
    projects.length ||
    statusFilters?.length ||
    hasVersionFilter ||
    operatorFailuresOnly,
  );

  const clearAllFilters = () => {
    setProjects([]);
    setSearchResetKey((key) => key + 1);
    requestAnimationFrame(() => {
      setSearchParams(
        (prev) => {
          const next = new URLSearchParams(prev);
          next.delete(SEARCH_PARAM);
          next.delete(PROJECT_FILTER_PARAM);
          next.delete(STATUS_FILTER_PARAM);
          next.delete(CLUSTER_VERSION_FILTER_PARAM);
          next.delete(OPERATOR_FAILURES_PARAM);
          return next;
        },
        { replace: true },
      );
    });
  };

  const emptyState = !isFiltered ? (
    <EmptyState titleText={t('No clusters found')} headingLevel="h2">
      <EmptyStateBody>{t('No clusters are provisioned for your organization yet.')}</EmptyStateBody>
    </EmptyState>
  ) : (
    <EmptyState titleText={t('No clusters match your filters')} headingLevel="h2">
      <EmptyStateBody>{t('Change or clear your filters to see more clusters.')}</EmptyStateBody>
    </EmptyState>
  );

  if (!checkingAccess && !accessError && (!allowed || (scopeToCatalog && !tenantId))) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  return (
    <ListPage
      title={t('Clusters')}
      description={
        readOnly
          ? t('Inspect add-on operator installation outcomes across clusters.')
          : t('OpenShift clusters provisioned for your organization.')
      }
      error={pageError}
      actions={
        !readOnly &&
        allowed && (
          <CreateButton service={Clusters} to="/clusters/create">
            {t('Create cluster')}
          </CreateButton>
        )
      }
    >
      <Stack hasGutter>
        <StackItem>
          <ListPageToolbar clearAllFilters={clearAllFilters}>
            <ToolbarContent>
              <ToolbarToggleGroup toggleIcon={<RhUiFilterFillIcon />} breakpoint="2xl">
                <ProjectFilter />
                <ClusterStatusFilter
                  selected={statusFilters}
                  onToggle={toggleStatusFilter}
                  onClear={clearStatusFilters}
                />
                <ClusterVersionFilter
                  clusterVersions={clusterVersions}
                  selected={versionFilterParams}
                  onToggle={toggleVersionFilter}
                  onClear={clearVersionFilter}
                  isLoading={versionsLoading}
                  loadError={versionLoadError}
                />
              </ToolbarToggleGroup>
              <ToolbarFilter
                categoryName={t('Search')}
                labels={search ? [search] : undefined}
                deleteLabel={() => setSearch('')}
              >
                <DebounceSearchInput
                  placeholder={t('Search by name')}
                  value={search}
                  onChange={setSearch}
                  resetKey={searchResetKey}
                  aria-label={t('Filter clusters by name')}
                />
              </ToolbarFilter>
              {canInspect && (
                <ToolbarItem>
                  <Checkbox
                    id="cluster-operator-failures"
                    label={t('Operator failures only')}
                    isChecked={operatorFailuresOnly}
                    onChange={(_event, checked) => setOperatorFailures(checked ? 'true' : '')}
                  />
                </ToolbarItem>
              )}
              <ToolbarGroup align={{ default: 'alignEnd' }}>
                <ToolbarItem>
                  <ViewSwitcher pageKey={CLUSTERS_LIST_VIEW_KEY} />
                </ToolbarItem>
              </ToolbarGroup>
            </ToolbarContent>
          </ListPageToolbar>
        </StackItem>
        <StackItem>
          {pageError ? (
            <div role="alert">
              <QueryErrorState
                error={pageError}
                title={t('Could not load clusters')}
                onRetry={
                  accessError
                    ? undefined
                    : () => {
                        if (catalog.error) {
                          void catalog.refetch();
                        }
                        if (hasVersionFilter && versionLoadError) {
                          void refetchVersions();
                        }
                      }
                }
              />
            </div>
          ) : catalogLoading || checkingAccess ? (
            <ListPageBody isLoading />
          ) : (
            <ClusterListResults
              key={listFilter}
              filter={listFilter}
              viewKey={CLUSTERS_LIST_VIEW_KEY}
              resolveClusterVersion={resolveClusterVersion}
              readOnly={readOnly}
              showOperatorStatus={canInspect}
              loading={pageLoading}
              emptyState={emptyState}
            />
          )}
        </StackItem>
      </Stack>
    </ListPage>
  );
};
