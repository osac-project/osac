import { Suspense, lazy, useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Alert, AlertActionCloseButton, Stack, Tab, TabTitleText, Tabs } from '@patternfly/react-core';
import { CubesIcon } from '@patternfly/react-icons';
import { useLocation, useNavigate, useSearchParams } from 'react-router-dom';
import type { ConsoleService } from '../../api/ConsoleService';
import { ServiceError } from '../../api/ConsoleService';
import { dashboardTitle, monitoringLinkFor, monitoringTabs } from '../../api/monitoring';
import type { ConsoleConfig } from '../../api/types';
import { EmptyListState } from '../../components/states/EmptyListState';
import { NotAvailableState } from '../../components/states/NotAvailableState';
import { PageStateSection } from '../../components/states/PageStateSection';
import { useConsoleSession } from '../../context/useConsoleSession';
import { PageLoading } from '../../components/PageLoading';
import { useServiceData } from '../../hooks/useServiceData';
import { RelayDatasourceApi } from './persesDatasourceApi';
import { useRelaySessionCheck } from './relaySession';
import { QueryClient } from '@tanstack/react-query';

const PersesDashboardView = lazy(() => {
  const nonce = document.querySelector<HTMLMetaElement>('meta[name="csp-nonce"]')?.content;
  // Perses's snackbar stylesheet is initialized by goober when the dashboard module loads.
  if (nonce) Object.assign(window, { __nonce__: nonce });
  return import('./PersesDashboardView');
});

type Props = {
  service: ConsoleService;
  persesApiPrefix?: string;
  checkHubAuth?: (signal: AbortSignal) => Promise<boolean>;
};

const description = 'View monitoring dashboards for the AI grid clusters.';

/**
 * The hub's Perses dashboards as tabs, when the BFF relays to a Perses (docs/bff.md, "The
 * Perses relay"): one tab per `dashboard-*` PersesDashboard in the configured project, selected
 * with `?dashboard=`. The monitoring team writes the dashboards; the console only shows them.
 */
const PersesMonitoring: React.FC<Props & { project: string }> = ({
  service,
  project,
  persesApiPrefix,
  checkHubAuth,
}) => {
  const datasourceApi = useMemo(() => new RelayDatasourceApi(Date.now, persesApiPrefix), [persesApiPrefix]);
  const [queryClient] = useState(
    () => new QueryClient({ defaultOptions: { queries: { refetchOnWindowFocus: false, retry: 0 } } }),
  );
  // The relay's 401 may be Perses's own refusal (RelayedError), so it asks the console to check.
  const { checkSession } = useConsoleSession();
  const pendingHubAuth = useRef<{ controller: AbortController; verified: Promise<boolean> }>(undefined);
  const [hubAuthError, setHubAuthError] = useState<Error>();
  useLayoutEffect(
    () => () => {
      pendingHubAuth.current?.controller.abort();
      pendingHubAuth.current = undefined;
    },
    [checkHubAuth],
  );
  const checkRelayedSession = useCallback(() => {
    if (!checkHubAuth) {
      checkSession?.();
      return;
    }
    if (pendingHubAuth.current) return pendingHubAuth.current.verified;
    const controller = new AbortController();
    setHubAuthError(undefined);
    const verified = checkHubAuth(controller.signal).then(
      (redirecting) => {
        if (redirecting || controller.signal.aborted) return false;
        pendingHubAuth.current = undefined;
        return true;
      },
      (cause: unknown) => {
        if (controller.signal.aborted) return false;
        pendingHubAuth.current = undefined;
        setHubAuthError(cause instanceof Error ? cause : new Error('Unable to reach the console server.'));
        checkSession?.();
        return false;
      },
    );
    pendingHubAuth.current = { controller, verified };
    return verified;
  }, [checkHubAuth, checkSession]);
  useRelaySessionCheck(queryClient, checkRelayedSession);
  const [dashboards, loaded, error, refresh] = useServiceData(
    async () => {
      try {
        return await service.listMonitoringDashboards(project);
      } catch (cause) {
        if (cause instanceof ServiceError && cause.status === 401 && (await checkRelayedSession())) {
          return service.listMonitoringDashboards(project);
        }
        throw cause;
      }
    },
    [],
    0,
  );
  const [params, setParams] = useSearchParams();
  const navigate = useNavigate();
  const { pathname } = useLocation();
  // A link inside a dashboard to a page of another app (such as the OpenShift console's Perses
  // viewer, which ACM's dashboards link to), which would be this console's 404.
  const [unreachableLink, setUnreachableLink] = useState<string>();
  const tabs = monitoringTabs(dashboards);
  const asked = params.get('dashboard');
  const selected = tabs.find((d) => d.metadata.name === asked) ?? tabs[0];

  const body = () => {
    if (!selected) {
      return (
        <EmptyListState title="No dashboards" icon={CubesIcon}>
          To show a dashboard here, add a Perses dashboard whose name starts with <code>dashboard-</code> and ends with{' '}
          <code>-admin</code> to the {project} project.
        </EmptyListState>
      );
    }
    return (
      <Stack hasGutter>
        {hubAuthError && (
          <Alert isInline variant="danger" title="Unable to check hub authentication">
            {hubAuthError.message}
          </Alert>
        )}
        <Tabs
          activeKey={selected.metadata.name}
          // A new tab starts from its own time range and variables: Perses's query parameters go.
          onSelect={(_event, key) => setParams({ dashboard: String(key) })}
          aria-label="Dashboards"
          data-testid="monitoring-tabs"
        >
          {tabs.map((d) => (
            <Tab
              key={d.metadata.name}
              eventKey={d.metadata.name}
              title={<TabTitleText>{dashboardTitle(d)}</TabTitleText>}
            />
          ))}
        </Tabs>
        {unreachableLink && (
          <Alert
            isInline
            variant="info"
            title="Link not available in this console"
            actionClose={<AlertActionCloseButton onClose={() => setUnreachableLink(undefined)} />}
          >
            The dashboard links to <code>{unreachableLink}</code>, which this console does not provide. Only links to
            other monitoring dashboards open here.
          </Alert>
        )}
        {/* Links in a dashboard are the dashboard author's: one to a page of this console's (another tab)
            opens here; a relative one to any other page would be this console's 404. Links to other
            sites, and clicks with a modifier key, are left alone. */}
        <div
          onClick={(event) => {
            const href = (event.target as HTMLElement).closest('a')?.getAttribute('href');
            if (
              !href ||
              !href.startsWith('/') ||
              href.startsWith('//') ||
              event.defaultPrevented ||
              event.button !== 0 ||
              event.metaKey ||
              event.ctrlKey ||
              event.shiftKey ||
              event.altKey
            ) {
              return;
            }
            event.preventDefault();
            const to = monitoringLinkFor(href, tabs, project, pathname);
            setUnreachableLink(to ? undefined : href);
            if (to) navigate(to);
          }}
        >
          <Suspense fallback={<PageLoading label="Loading dashboard" />}>
            <PersesDashboardView
              key={selected.metadata.name}
              dashboard={selected}
              datasourceApi={datasourceApi}
              queryClient={queryClient}
            />
          </Suspense>
        </div>
      </Stack>
    );
  };

  return (
    <PageStateSection
      title="Monitoring"
      description={description}
      loaded={loaded}
      error={error && (hubAuthError ?? error)}
      onRetry={() => void refresh()}
      subject="Dashboards"
      loadingLabel="Loading dashboards"
    >
      {body()}
    </PageStateSection>
  );
};

/**
 * Monitoring without a Perses relay (the chart's `console.perses.url` unset): the page says so and
 * names the Helm values that turn it on (charts/ai-grid-provider-console/values.yaml).
 */
const MonitoringNotConfigured: React.FC = () => (
  <PageStateSection
    title="Monitoring"
    description={description}
    loaded
    onRetry={() => undefined}
    subject="Monitoring"
    loadingLabel="Loading monitoring"
  >
    <NotAvailableState title="Monitoring is not set up for this console">
      To view the hub&apos;s Perses dashboards here, ask your hub administrator to set <code>console.perses.url</code>{' '}
      and <code>console.perses.project</code> in the console&apos;s Helm values.
    </NotAvailableState>
  </PageStateSection>
);

/** /monitoring: the hub's Perses dashboards when the BFF relays to a Perses, else what turns them on. */
export const MonitoringPage: React.FC<Props> = ({ service, persesApiPrefix, checkHubAuth }) => {
  const [config, loaded, error, refresh] = useServiceData<ConsoleConfig | undefined>(
    () => service.getConfig(),
    undefined,
    0,
  );
  // Without the configuration the page can't tell whether the console has a Perses: say so rather
  // than claim it has none. The header stays while it loads.
  if (!config) {
    return (
      <PageStateSection
        title="Monitoring"
        loaded={loaded}
        error={error}
        onRetry={() => void refresh()}
        subject="Monitoring"
        object="console settings"
        loadingLabel="Loading monitoring"
      />
    );
  }
  if (config.monitoring.enabled) {
    return (
      <PersesMonitoring
        service={service}
        project={config.monitoring.persesProject}
        persesApiPrefix={persesApiPrefix}
        checkHubAuth={config.monitoring.hubOAuthEnabled ? checkHubAuth : undefined}
      />
    );
  }
  return <MonitoringNotConfigured />;
};
