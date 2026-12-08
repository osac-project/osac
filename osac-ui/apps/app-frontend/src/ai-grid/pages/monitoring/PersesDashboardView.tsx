// One Perses dashboard from the hub, rendered with Perses's own React components, as
// odh-dashboard's Observability page does (packages/observability). Loaded lazily: Perses, its
// MUI theme and its chart library add about 1 MB (gzipped) that no other page needs.
import { useMemo, useState } from 'react';
import createCache from '@emotion/cache';
import { CacheProvider } from '@emotion/react';
import { ThemeProvider } from '@mui/material';
import { Flex, FlexItem, Stack, StackItem } from '@patternfly/react-core';
import type { BuiltinVariableDefinition, DashboardResource } from '@perses-dev/client';
import { ChartsProvider, SnackbarProvider } from '@perses-dev/components';
import {
  Dashboard,
  DashboardProvider,
  DashboardStickyToolbar,
  DatasourceStoreProvider,
  PanelFocusProvider,
  VariableProviderWithQueryParams,
} from '@perses-dev/dashboards';
import {
  DataQueriesProvider,
  PluginRegistry,
  TimeRangeControls,
  TimeRangeProviderWithQueryParams,
  useInitialRefreshInterval,
  useInitialTimeRange,
  usePluginBuiltinVariableDefinitions,
} from '@perses-dev/plugin-system';
import { type QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { QueryParamProvider } from 'use-query-params';
import { ReactRouter6Adapter } from 'use-query-params/adapters/react-router-6';

import { type ClusterLookup, clusterDetailsVariables } from './clusterDetails';
import { ClusterDetailsVariables } from './ClusterDetailsVariables';
import {
  hasOrganizationVariable,
  organizationLabels,
  withOrganizationNames,
} from './organizationVariable';
import { type PageTheme, usePageTheme } from './pageTheme';
import type { RelayDatasourceApi } from './persesDatasourceApi';
import { pluginLoader } from './persesPlugins';
import { patternFlyTheme } from './persesTheme';
import { useRelaySessionCheck } from './relaySession';
import { useClusterLookup } from './useClusterLookup';
import { useOrganizationNames } from './useOrganizationNames';
import { PageLoading } from '../../components/PageLoading';
import { LoadFailedAlert } from '../../components/states/LoadFailedAlert';
import { StaleDataAlert } from '../../components/states/StaleDataAlert';

// The hub's dashboards write PatternFly markup in their Markdown panels: the cluster dashboard's
// "Cluster details" is a horizontal description list (ai-grid-cluster-gitops
// apps/ai-grid-o11y/manifests/perses-dashboard-cluster.yaml). PatternFly's component styles load
// with the components that use them, and nothing on this page uses a description list, so opened
// directly the panel had no layout.
import '@patternfly/patternfly/components/DescriptionList/description-list.css';

// PatternFly's look for Perses, as odh-dashboard and the OpenShift console's monitoring plugin do:
// one for each of PatternFly's themes, built the first time the page shows in it.
const themes: Partial<Record<PageTheme, ReturnType<typeof patternFlyTheme>>> = {};
const themeFor = (mode: PageTheme) => (themes[mode] ??= patternFlyTheme(mode));
// OSAC publishes the per-document style nonce for federated components.
const styleNonce = document.querySelector<HTMLMetaElement>('meta[name="csp-nonce"]')?.content;
const styleCache = styleNonce ? createCache({ key: 'ai-grid', nonce: styleNonce }) : undefined;

type Props = {
  dashboard: DashboardResource;
  datasourceApi: RelayDatasourceApi;
  queryClient: QueryClient;
};

/**
 * Says when a list the dashboard reads beside its own data failed, as ClusterLoadNote does on the
 * Models pages: "Showing the last loaded ..." while some of it is on screen, "Unable to load ..."
 * when none is. Compact, so the dashboard stays the page.
 */
const SideLoadNote: React.FC<{
  object: string;
  error: Error;
  shown: boolean;
  onRetry: () => void;
}> = ({ object, error, shown, onRetry }) =>
  shown ? (
    <StaleDataAlert isCompact object={object} error={error} onRetry={onRetry} />
  ) : (
    <LoadFailedAlert isCompact object={object} error={error} onRetry={onRetry} />
  );

/**
 * The built-in variables Perses's own dashboard view defines (dashboards ViewDashboard): the
 * dashboard's name and project, and those the plugins add (such as Prometheus's $__interval). A
 * query or link that uses them, like ACM's `project=$__project`, gets their values.
 */
const useBuiltinVariables = (dashboard: DashboardResource): BuiltinVariableDefinition[] => {
  const { data: pluginBuiltins } = usePluginBuiltinVariableDefinitions();
  const { name, project } = dashboard.metadata;
  return useMemo(
    () => [
      {
        kind: 'BuiltinVariable',
        spec: {
          name: '__dashboard',
          value: () => name,
          source: 'Dashboard',
          display: {
            name: '__dashboard',
            description: 'The name of the current dashboard',
            hidden: true,
          },
        },
      },
      {
        kind: 'BuiltinVariable',
        spec: {
          name: '__project',
          value: () => project,
          source: 'Dashboard',
          display: {
            name: '__project',
            description: 'The name of the current dashboard project',
            hidden: true,
          },
        },
      },
      ...(pluginBuiltins ?? []),
    ],
    [name, project, pluginBuiltins],
  );
};

/**
 * The dashboard inside Perses's plugin registry: its time range and variables, kept in the URL
 * (start, end, refresh, var-<name>) as Perses's own view and odh-dashboard keep them, so a reload or
 * a link with var-<name> opens it as it was.
 */
const DashboardBody: React.FC<
  Omit<Props, 'queryClient'> & { clusterDetails: string[]; clusterLookup: ClusterLookup }
> = ({ dashboard, datasourceApi, clusterDetails, clusterLookup }) => {
  const [timeZone, setTimeZone] = useState('local');
  const initialTimeRange = useInitialTimeRange(dashboard.spec.duration || '1h');
  const initialRefreshInterval = useInitialRefreshInterval(dashboard.spec.refreshInterval || '0s');
  const builtinVariables = useBuiltinVariables(dashboard);
  return (
    <TimeRangeProviderWithQueryParams
      initialTimeRange={initialTimeRange}
      initialRefreshInterval={initialRefreshInterval}
    >
      <VariableProviderWithQueryParams
        initialVariableDefinitions={dashboard.spec.variables}
        builtinVariableDefinitions={builtinVariables}
      >
        {clusterDetails.length > 0 && (
          <ClusterDetailsVariables names={clusterDetails} lookup={clusterLookup} />
        )}
        <DatasourceStoreProvider dashboardResource={dashboard} datasourceApi={datasourceApi}>
          <DataQueriesProvider definitions={[]}>
            <DashboardProvider initialState={{ isEditMode: false, dashboardResource: dashboard }}>
              {/* One row: the dashboard's variables on the left, its time controls on the right, both
                  on the row's bottom edge so the inputs line up. */}
              <Flex
                justifyContent={{ default: 'justifyContentSpaceBetween' }}
                alignItems={{ default: 'alignItemsFlexEnd' }}
                flexWrap={{ default: 'wrap' }}
              >
                <FlexItem grow={{ default: 'grow' }} className="pf-v6-u-pb-sm">
                  {/* The padding offsets the toolbar's own margin-bottom: -8px, which lets the select
                      hang 8px below the edge this row aligns on. */}
                  <DashboardStickyToolbar initialVariableIsSticky={false} />
                </FlexItem>
                <Flex
                  spaceItems={{ default: 'spaceItemsSm' }}
                  alignItems={{ default: 'alignItemsCenter' }}
                >
                  <FlexItem>Time period:</FlexItem>
                  {/* As odh-dashboard's HeaderTimeRangeControls: no zoom buttons and no refresh-interval
                      picker, whose fixed options (Off to 60s) can't show a dashboard's own interval
                      such as ACM's 5m. That interval still applies; the refresh button refreshes now. */}
                  <TimeRangeControls
                    showTimeRangeSelector
                    showRefreshButton
                    showRefreshInterval={false}
                    showCustomTimeRange
                    showZoomButtons={false}
                    timeZone={timeZone}
                    onTimeZoneChange={(option) => setTimeZone(option.value)}
                  />
                </Flex>
              </Flex>
              <Dashboard />
            </DashboardProvider>
          </DataQueriesProvider>
        </DatasourceStoreProvider>
      </VariableProviderWithQueryParams>
    </TimeRangeProviderWithQueryParams>
  );
};

/** The dashboard's time range, refresh, variables and panels, in the page's light or dark theme. */
const PersesDashboardView: React.FC<Props> = ({ dashboard, datasourceApi, queryClient }) => {
  const { muiTheme, chartsTheme } = themeFor(usePageTheme());
  // A 401 from the relay may be Perses's or a datasource's, not the session's: the console checks.
  useRelaySessionCheck(queryClient);
  // Here, outside Perses's query client: Clusters/List is the console's own query.
  const clusterDetails = useMemo(() => clusterDetailsVariables(dashboard), [dashboard]);
  const clusterLookup = useClusterLookup(clusterDetails.length > 0);
  // Tenants/List too, for a dashboard that filters by organization ID: its select shows names.
  const byOrganization = useMemo(() => hasOrganizationVariable(dashboard), [dashboard]);
  const organizations = useOrganizationNames(byOrganization);
  const named = useMemo(
    () => withOrganizationNames(dashboard, organizations.data),
    [dashboard, organizations.data],
  );
  // Perses reads a dashboard's variables once, when its variable provider mounts, so the dashboard
  // waits for the first answer (or failure: then the select shows IDs), and mounts again when the
  // names change, keeping its time range and variables, which are in the URL.
  const names = useMemo(
    () => JSON.stringify(organizationLabels(organizations.data)),
    [organizations.data],
  );
  if (byOrganization && !organizations.loaded) {
    return <PageLoading label="Loading dashboard" />;
  }
  const content = (
    <Stack hasGutter>
      {byOrganization && organizations.error && (
        <StackItem>
          <SideLoadNote
            object="organizations"
            error={organizations.error}
            shown={organizations.data.length > 0}
            onRetry={() => void organizations.refresh()}
          />
        </StackItem>
      )}
      {clusterDetails.length > 0 && clusterLookup.error && (
        <StackItem>
          <SideLoadNote
            object="clusters"
            error={clusterLookup.error}
            shown={(clusterLookup.clusters?.size ?? 0) > 0}
            onRetry={() => void clusterLookup.refresh()}
          />
        </StackItem>
      )}
      <StackItem>
        <QueryClientProvider client={queryClient}>
          <QueryParamProvider adapter={ReactRouter6Adapter}>
            <ThemeProvider theme={muiTheme}>
              <ChartsProvider chartsTheme={chartsTheme}>
                <SnackbarProvider
                  anchorOrigin={{ vertical: 'bottom', horizontal: 'right' }}
                  variant="default"
                >
                  <PluginRegistry pluginLoader={pluginLoader}>
                    <PanelFocusProvider>
                      {/* A changed organization name remounts the body; selections live in the URL and survive, but
                          Perses's in-memory state (panel focus, time zone) resets. */}
                      <DashboardBody
                        key={names}
                        dashboard={named}
                        datasourceApi={datasourceApi}
                        clusterDetails={clusterDetails}
                        clusterLookup={clusterLookup}
                      />
                    </PanelFocusProvider>
                  </PluginRegistry>
                </SnackbarProvider>
              </ChartsProvider>
            </ThemeProvider>
          </QueryParamProvider>
        </QueryClientProvider>
      </StackItem>
    </Stack>
  );
  return styleCache ? <CacheProvider value={styleCache}>{content}</CacheProvider> : content;
};

export default PersesDashboardView;
