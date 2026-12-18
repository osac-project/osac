import { lazy, Suspense, useCallback, useLayoutEffect, useMemo, useRef, type PropsWithChildren } from 'react';
import { Alert, PageSection } from '@patternfly/react-core';
import { TransportProvider } from '@connectrpc/connect-query';
import { Navigate, Route, Routes, useLocation, useParams } from 'react-router-dom';
import { ServiceError } from '../api/ConsoleService';
import { createConsoleTransport } from '../api/connect/transport';
import { ByParams } from '../components/ByParams';
import { NoticeToast } from '../components/NoticeToast';
import { PageErrorBoundary } from '../components/PageErrorBoundary';
import { PageLoading } from '../components/PageLoading';
import { ErrorState } from '../components/states/ErrorState';
import { FullPageState } from '../components/states/FullPageState';
import { NotFoundState } from '../components/states/NotFoundState';
import { useConsoleSession } from '../context/useConsoleSession';
import { useBackgroundWrites } from '../notifications/useBackgroundWrites';
import { CatalogPagesContext } from '../pages/catalogPages';
import { ClusterPagesContext } from '../pages/clusters/clusterPages';
import { type ApiRouting, guardApiRouting } from './apiRouting';
import { ensureHubAuth } from './ensureHubAuth';
import FulfillmentTransportProvider from './FulfillmentTransportProvider';
import { pluginModelPaths, pluginModelRoutes, pluginSectionPath, pluginSections } from './pluginPaths';
import { PLUGIN_API_PREFIX, PLUGIN_PERSES_API, pluginConsoleService } from './pluginConsoleService';
import { usePluginRouting } from './pluginRoutingContext';
import UnconfirmedWrites from './UnconfirmedWrites';

const OVERVIEW_PATH = pluginSectionPath('overview');
const clusterPages = { listPath: pluginSectionPath('clusters'), title: 'Grid clusters', showSkeleton: true };

const catalogPages = {
  ...pluginModelPaths,
  modelsPath: pluginSectionPath('models'),
  modelMapPath: OVERVIEW_PATH,
  subscriptionsPath: pluginSectionPath('subscriptions'),
  showSkeleton: true,
};

const ModelsPage = lazy(() => import('../pages/models/ModelsPage').then((m) => ({ default: m.ModelsPage })));
const ModelWizard = lazy(() => import('../pages/models/ModelWizard').then((m) => ({ default: m.ModelWizard })));
const ModelEditPage = lazy(() => import('../pages/models/ModelEditPage').then((m) => ({ default: m.ModelEditPage })));
const ModelDetailsPage = lazy(() =>
  import('../pages/models/ModelDetailsPage').then((m) => ({ default: m.ModelDetailsPage })),
);
const FulfillmentModelsPage = import.meta.env.DEV
  ? lazy(() => import('./fulfillment-models/FulfillmentModelsPage').then((m) => ({ default: m.FulfillmentModelsPage })))
  : ModelsPage;
const FulfillmentModelDetailsPage = import.meta.env.DEV
  ? lazy(() =>
      import('./fulfillment-models/FulfillmentModelDetailsPage').then((m) => ({
        default: m.FulfillmentModelDetailsPage,
      })),
    )
  : ModelDetailsPage;
const SubscriptionsPage = lazy(() =>
  import('../pages/subscriptions/SubscriptionsPage').then((m) => ({ default: m.SubscriptionsPage })),
);
const CreateSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/CreateSubscriptionPage').then((m) => ({ default: m.CreateSubscriptionPage })),
);
const EditSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/EditSubscriptionPage').then((m) => ({ default: m.EditSubscriptionPage })),
);
const ViewSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/ViewSubscriptionPage').then((m) => ({ default: m.ViewSubscriptionPage })),
);
const MonitoringPage = lazy(() =>
  import('../pages/monitoring/MonitoringPage').then((m) => ({ default: m.MonitoringPage })),
);
const OverviewPage = lazy(() => import('./OverviewPage').then((m) => ({ default: m.OverviewPage })));
const ClusterOverviewPage = lazy(() => import('./OverviewPage').then((m) => ({ default: m.ClusterOverviewPage })));
const ClustersPage = lazy(() => import('../pages/clusters/ClustersPage').then((m) => ({ default: m.ClustersPage })));
const ClusterDetailsPage = lazy(() =>
  import('../pages/clusters/ClusterDetailsPage').then((m) => ({ default: m.ClusterDetailsPage })),
);

const PluginNotFound = () => (
  <PageSection isFilled>
    <NotFoundState what="Page" headingLevel="h1" listPath={OVERVIEW_PATH} listLabel="Overview" />
  </PageSection>
);

const PluginRedirect = ({ to }: { to: string }) => {
  const { search, hash, state } = useLocation();
  return <Navigate to={{ pathname: to, search, hash }} state={state} replace />;
};

const LegacyModelRedirect = ({ pathFor }: { pathFor: (id: string) => string }) => {
  const { id } = useParams<'id'>();
  return id ? <PluginRedirect to={pathFor(id)} /> : <PluginNotFound />;
};

const ProviderAdminRoutes = () => {
  const { user, userLoaded, userError, checkSession } = useConsoleSession();

  if (!userLoaded) {
    return <PageLoading label="Checking AI grid access" />;
  }
  if (!user) {
    const expired = userError instanceof ServiceError && userError.isUnauthenticated;
    return (
      <PageSection>
        <ErrorState
          title={expired ? 'Session expired' : 'Unable to check AI grid access'}
          headingLevel="h1"
          retryLabel={expired ? 'Reload' : 'Retry'}
          onRetry={expired ? () => window.location.reload() : () => checkSession?.()}
        >
          {expired ? 'Reload OSAC to sign in again.' : userError?.message}
        </ErrorState>
      </PageSection>
    );
  }
  if (!user.isProviderAdmin) {
    return <FullPageState title="No access">AI grid requires Cloud Provider Admin access.</FullPageState>;
  }
  return <ConfiguredRoutes key={user.username} />;
};

const RouteTransports = ({ children, routing }: PropsWithChildren<{ routing: ApiRouting }>) => {
  const { checkSession } = useConsoleSession();
  const { hasUnconfirmedWrite } = useBackgroundWrites();
  const currentRouting = useRef(routing);
  useLayoutEffect(() => {
    currentRouting.current = routing;
  }, [routing]);
  const getRouting = useCallback(() => currentRouting.current, []);
  const transport = useMemo(
    () =>
      createConsoleTransport({
        checkSession,
        baseUrl: `${window.location.origin}${PLUGIN_API_PREFIX}`,
        guards: [(next) => (request) => guardApiRouting(getRouting(), 'provider', hasUnconfirmedWrite)(next)(request)],
      }),
    [checkSession, getRouting, hasUnconfirmedWrite],
  );
  return (
    <TransportProvider transport={transport}>
      <FulfillmentTransportProvider checkSession={checkSession} routing={routing} getRouting={getRouting}>
        {children}
      </FulfillmentTransportProvider>
    </TransportProvider>
  );
};

const ConfiguredRoutes = () => {
  const { configError, reloadConfig } = useConsoleSession();
  const { pathname } = useLocation();
  const routing = usePluginRouting();
  if (configError) {
    return (
      <PageSection>
        <ErrorState
          title="Unable to load AI grid API configuration"
          headingLevel="h1"
          onRetry={() => void reloadConfig?.()}
        >
          {configError.message}
        </ErrorState>
      </PageSection>
    );
  }
  if (!routing) return <PageLoading label="Loading AI grid configuration" />;
  const fulfillmentModelsEnabled = routing.models === 'fulfillment';

  return (
    <RouteTransports routing={routing}>
      {routing.writesPaused.length > 0 && (
        <Alert isInline variant="warning" title={`Writes are paused for ${routing.writesPaused.join(', ')}`} />
      )}
      <UnconfirmedWrites routing={routing} />
      {routing.models !== routing.subscriptions && pathname.startsWith(pluginSectionPath('subscriptions')) && (
        <Alert isInline variant="warning" title="Subscription writes are paused">
          Model and subscription APIs must use the same service to save subscriptions.
        </Alert>
      )}
      <ClusterPagesContext.Provider value={clusterPages}>
        <CatalogPagesContext.Provider value={catalogPages}>
          <NoticeToast />
          <PageErrorBoundary resetKey={pathname}>
            <Suspense fallback={<PageLoading label="Loading page" />}>
              <Routes>
                <Route index element={<PluginRedirect to={OVERVIEW_PATH} />} />
                <Route
                  path={pluginSections.overview}
                  element={fulfillmentModelsEnabled ? <ClusterOverviewPage /> : <OverviewPage />}
                />
                <Route
                  path={pluginSections.monitoring}
                  element={
                    <MonitoringPage
                      service={pluginConsoleService}
                      persesApiPrefix={PLUGIN_PERSES_API}
                      checkHubAuth={ensureHubAuth}
                    />
                  }
                />
                <Route path={pluginSections.clusters} element={<ClustersPage />} />
                <Route
                  path={`${pluginSections.clusters}/:name`}
                  element={
                    <ByParams>
                      <ClusterDetailsPage />
                    </ByParams>
                  }
                />
                {fulfillmentModelsEnabled ? (
                  <>
                    <Route path={pluginSections.models} element={<FulfillmentModelsPage />} />
                    <Route path={pluginModelRoutes.deploy} element={<PluginNotFound />} />
                    <Route path={pluginModelRoutes.edit} element={<PluginNotFound />} />
                    {[pluginModelRoutes.view, pluginModelRoutes.viewDetails].map((path) => (
                      <Route
                        key={path}
                        path={path}
                        element={
                          <ByParams>
                            <FulfillmentModelDetailsPage />
                          </ByParams>
                        }
                      />
                    ))}
                  </>
                ) : (
                  <>
                    <Route path={pluginSections.models} element={<ModelsPage />} />
                    <Route path={pluginModelRoutes.deploy} element={<ModelWizard />} />
                    {[pluginModelRoutes.view, pluginModelRoutes.viewDetails].map((path) => (
                      <Route
                        key={path}
                        path={path}
                        element={
                          <ByParams>
                            <ModelDetailsPage />
                          </ByParams>
                        }
                      />
                    ))}
                    <Route
                      path={pluginModelRoutes.edit}
                      element={
                        <ByParams>
                          <ModelEditPage />
                        </ByParams>
                      }
                    />
                  </>
                )}
                <Route path={pluginSections.subscriptions} element={<SubscriptionsPage />} />
                <Route path={`${pluginSections.subscriptions}/create`} element={<CreateSubscriptionPage />} />
                <Route
                  path={`${pluginSections.subscriptions}/edit/:id`}
                  element={
                    <ByParams>
                      <EditSubscriptionPage />
                    </ByParams>
                  }
                />
                <Route
                  path={`${pluginSections.subscriptions}/view/:id`}
                  element={
                    <ByParams>
                      <ViewSubscriptionPage />
                    </ByParams>
                  }
                />
                <Route
                  path={pluginModelRoutes.legacyEditView}
                  element={<PluginRedirect to={pluginModelPaths.modelEditPath('view')} />}
                />
                <Route
                  path={`${pluginSections.models}/*`}
                  element={
                    <Routes>
                      <Route path=":id" element={<LegacyModelRedirect pathFor={pluginModelPaths.modelViewPath} />} />
                      <Route
                        path=":id/edit"
                        element={<LegacyModelRedirect pathFor={pluginModelPaths.modelEditPath} />}
                      />
                      <Route path="*" element={<PluginNotFound />} />
                    </Routes>
                  }
                />
                <Route path="*" element={<PluginNotFound />} />
              </Routes>
            </Suspense>
          </PageErrorBoundary>
        </CatalogPagesContext.Provider>
      </ClusterPagesContext.Provider>
    </RouteTransports>
  );
};

export default ProviderAdminRoutes;
