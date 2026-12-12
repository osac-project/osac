import { lazy, Suspense } from 'react';
import { Navigate, Route, Routes, useLocation } from 'react-router-dom';
import type { ConsoleService } from './api/ConsoleService';
import { ByParams } from './components/ByParams';
import { NotFoundPage } from './components/NotFoundPage';
import { PageErrorBoundary } from './components/PageErrorBoundary';
import { PageLoading } from './components/PageLoading';
import { OrganizationRoutes } from './pages/organizations/OrganizationRoutes';
// Every page loads when it is first opened, so the first download is the shell alone: the landing
// page (/ goes to /ai-grid, the map) brings Leaflet, which no other page needs.
const ClustersPage = lazy(() => import('./pages/clusters/ClustersPage').then((m) => ({ default: m.ClustersPage })));

const ClusterDetailsPage = lazy(() =>
  import('./pages/clusters/ClusterDetailsPage').then((m) => ({ default: m.ClusterDetailsPage })),
);
const AiGridPage = lazy(() => import('./pages/grid/AiGridPage').then((m) => ({ default: m.AiGridPage })));
const MonitoringPage = lazy(() =>
  import('./pages/monitoring/MonitoringPage').then((m) => ({ default: m.MonitoringPage })),
);
const ModelDetailsPage = lazy(() =>
  import('./pages/models/ModelDetailsPage').then((m) => ({ default: m.ModelDetailsPage })),
);
const ModelEditPage = lazy(() => import('./pages/models/ModelEditPage').then((m) => ({ default: m.ModelEditPage })));
const ModelWizard = lazy(() => import('./pages/models/ModelWizard').then((m) => ({ default: m.ModelWizard })));
const ModelsPage = lazy(() => import('./pages/models/ModelsPage').then((m) => ({ default: m.ModelsPage })));
const CreateSubscriptionPage = lazy(() =>
  import('./pages/subscriptions/CreateSubscriptionPage').then((m) => ({ default: m.CreateSubscriptionPage })),
);
const EditSubscriptionPage = lazy(() =>
  import('./pages/subscriptions/EditSubscriptionPage').then((m) => ({ default: m.EditSubscriptionPage })),
);
const SubscriptionsPage = lazy(() =>
  import('./pages/subscriptions/SubscriptionsPage').then((m) => ({ default: m.SubscriptionsPage })),
);
const ViewSubscriptionPage = lazy(() =>
  import('./pages/subscriptions/ViewSubscriptionPage').then((m) => ({ default: m.ViewSubscriptionPage })),
);

type Props = { service: ConsoleService };

// Ported from krisv/ai-grid-cloud-provider-poc src/app/App.tsx at 62319b8.
export const AppRoutes: React.FC<Props> = ({ service }) => (
  <PageErrorBoundary resetKey={useLocation().pathname}>
    <Suspense fallback={<PageLoading label="Loading page" />}>
      <Pages service={service} />
    </Suspense>
  </PageErrorBoundary>
);

const Pages: React.FC<Props> = ({ service }) => (
  <Routes>
    <Route path="/" element={<Navigate to="/ai-grid" replace />} />
    <Route path="/ai-grid" element={<AiGridPage />} />
    <Route path="/monitoring" element={<MonitoringPage service={service} />} />
    <Route path="/clusters" element={<ClustersPage />} />
    <Route
      path="/clusters/:name"
      element={
        <ByParams>
          <ClusterDetailsPage />
        </ByParams>
      }
    />
    <Route path="/organizations/*" element={<OrganizationRoutes fallback={<NotFoundPage />} />} />
    <Route path="/models" element={<ModelsPage />} />
    <Route path="/models/deploy" element={<ModelWizard />} />
    <Route
      path="/models/:id"
      element={
        <ByParams>
          <ModelDetailsPage />
        </ByParams>
      }
    />
    <Route
      path="/models/:id/edit"
      element={
        <ByParams>
          <ModelEditPage />
        </ByParams>
      }
    />
    {/* The subscription pages read the backend over Connect (useSubscriptions), not the service. */}
    <Route path="/subscriptions" element={<SubscriptionsPage />} />
    <Route path="/subscriptions/create" element={<CreateSubscriptionPage />} />
    <Route
      path="/subscriptions/view/:id"
      element={
        <ByParams>
          <ViewSubscriptionPage />
        </ByParams>
      }
    />
    <Route
      path="/subscriptions/edit/:id"
      element={
        <ByParams>
          <EditSubscriptionPage />
        </ByParams>
      }
    />
    <Route path="*" element={<NotFoundPage />} />
  </Routes>
);
