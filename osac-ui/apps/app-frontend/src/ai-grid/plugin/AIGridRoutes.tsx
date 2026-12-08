import { Suspense, lazy } from 'react';
import { Navigate, Outlet, Route, Routes, useLocation } from 'react-router-dom';
import { PageSection } from '@patternfly/react-core';

import { useTranslation } from '@osac/ui-components/hooks/useTranslation';

import { PluginConfigProvider } from './PluginConfigProvider';
import { PLUGIN_PERSES_API, pluginConsoleService } from './pluginConsoleService';
import { AI_GRID_PATH } from './pluginPaths';
import { ServiceError } from '../api/ConsoleService';
import { ByParams } from '../components/ByParams';
import { NoticeToast } from '../components/NoticeToast';
import { PageErrorBoundary } from '../components/PageErrorBoundary';
import { PageLoading } from '../components/PageLoading';
import { ErrorState } from '../components/states/ErrorState';
import { FullPageState } from '../components/states/FullPageState';
import { NotFoundState } from '../components/states/NotFoundState';
import { useConsoleSession } from '../context/useConsoleSession';
import { CatalogPagesContext } from '../pages/catalogPages';
import { ClusterPagesContext } from '../pages/clusters/clusterPages';

import '../ai-grid.css';

const OVERVIEW_PATH = `${AI_GRID_PATH}/overview`;
const clusterPages = {
  listPath: `${AI_GRID_PATH}/clusters`,
  title: 'Grid clusters',
  showSkeleton: true,
};

const catalogPages = {
  modelsPath: `${AI_GRID_PATH}/models`,
  subscriptionsPath: `${AI_GRID_PATH}/subscriptions`,
  showSkeleton: true,
};

const ModelsPage = lazy(() =>
  import('../pages/models/ModelsPage').then((m) => ({ default: m.ModelsPage })),
);
const ModelWizard = lazy(() =>
  import('../pages/models/ModelWizard').then((m) => ({ default: m.ModelWizard })),
);
const ModelEditPage = lazy(() =>
  import('../pages/models/ModelEditPage').then((m) => ({ default: m.ModelEditPage })),
);
const ModelDetailsPage = lazy(() =>
  import('../pages/models/ModelDetailsPage').then((m) => ({ default: m.ModelDetailsPage })),
);
const SubscriptionsPage = lazy(() =>
  import('../pages/subscriptions/SubscriptionsPage').then((m) => ({
    default: m.SubscriptionsPage,
  })),
);
const CreateSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/CreateSubscriptionPage').then((m) => ({
    default: m.CreateSubscriptionPage,
  })),
);
const EditSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/EditSubscriptionPage').then((m) => ({
    default: m.EditSubscriptionPage,
  })),
);
const ViewSubscriptionPage = lazy(() =>
  import('../pages/subscriptions/ViewSubscriptionPage').then((m) => ({
    default: m.ViewSubscriptionPage,
  })),
);
const MonitoringPage = lazy(() =>
  import('../pages/monitoring/MonitoringPage').then((m) => ({ default: m.MonitoringPage })),
);
const OverviewPage = lazy(() =>
  import('./OverviewPage').then((m) => ({ default: m.OverviewPage })),
);
const ClustersPage = lazy(() =>
  import('../pages/clusters/ClustersPage').then((m) => ({ default: m.ClustersPage })),
);
const ClusterDetailsPage = lazy(() =>
  import('../pages/clusters/ClusterDetailsPage').then((m) => ({ default: m.ClusterDetailsPage })),
);

const AIGridNotFound = () => (
  <PageSection isFilled>
    <NotFoundState what="Page" headingLevel="h1" listPath={OVERVIEW_PATH} listLabel="Overview" />
  </PageSection>
);

const ProviderAdminRoutes = () => {
  const { t } = useTranslation();
  const { user, userLoaded, userError, checkSession } = useConsoleSession();
  const { pathname } = useLocation();

  if (!userLoaded) {
    return <PageLoading label={t('Checking AI grid access')} />;
  }
  if (!user) {
    const expired = userError instanceof ServiceError && userError.isUnauthenticated;
    return (
      <PageSection>
        <ErrorState
          title={expired ? t('Session expired') : t('Unable to check AI grid access')}
          headingLevel="h1"
          retryLabel={expired ? t('Reload') : t('Retry')}
          onRetry={expired ? () => window.location.reload() : () => checkSession?.()}
        >
          {expired ? t('Reload OSAC to sign in again.') : userError?.message}
        </ErrorState>
      </PageSection>
    );
  }
  if (!user.isProviderAdmin) {
    return (
      <FullPageState title={t('No access')}>
        {t('AI grid requires Cloud Provider Admin access.')}
      </FullPageState>
    );
  }

  return (
    <ClusterPagesContext.Provider value={clusterPages}>
      <CatalogPagesContext.Provider value={catalogPages}>
        <NoticeToast />
        <PageErrorBoundary resetKey={pathname}>
          <Suspense fallback={<PageLoading label={t('Loading page')} />}>
            <Routes>
              <Route index element={<Navigate to={OVERVIEW_PATH} replace />} />
              <Route path="overview" element={<OverviewPage />} />
              <Route
                path="monitoring"
                element={
                  <MonitoringPage
                    service={pluginConsoleService}
                    persesApiPrefix={PLUGIN_PERSES_API}
                  />
                }
              />
              <Route path="clusters" element={<ClustersPage />} />
              <Route
                path="clusters/:name"
                element={
                  <ByParams>
                    <ClusterDetailsPage />
                  </ByParams>
                }
              />
              <Route
                element={
                  <PluginConfigProvider>
                    <Outlet />
                  </PluginConfigProvider>
                }
              >
                <Route path="models" element={<ModelsPage />} />
                <Route path="models/deploy" element={<ModelWizard />} />
                <Route
                  path="models/:id"
                  element={
                    <ByParams>
                      <ModelDetailsPage />
                    </ByParams>
                  }
                />
                <Route
                  path="models/:id/edit"
                  element={
                    <ByParams>
                      <ModelEditPage />
                    </ByParams>
                  }
                />
              </Route>
              <Route path="subscriptions" element={<SubscriptionsPage />} />
              <Route path="subscriptions/create" element={<CreateSubscriptionPage />} />
              <Route
                path="subscriptions/edit/:id"
                element={
                  <ByParams>
                    <EditSubscriptionPage />
                  </ByParams>
                }
              />
              <Route
                path="subscriptions/view/:id"
                element={
                  <ByParams>
                    <ViewSubscriptionPage />
                  </ByParams>
                }
              />
              <Route path="*" element={<AIGridNotFound />} />
            </Routes>
          </Suspense>
        </PageErrorBoundary>
      </CatalogPagesContext.Provider>
    </ClusterPagesContext.Provider>
  );
};

export default ProviderAdminRoutes;
