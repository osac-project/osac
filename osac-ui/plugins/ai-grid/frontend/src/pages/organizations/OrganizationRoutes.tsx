import { lazy, type ReactNode } from 'react';
import { Route, Routes } from 'react-router-dom';
import { ByParams } from '../../components/ByParams';

const OrganizationDetailsPage = lazy(() =>
  import('./OrganizationDetailsPage').then((m) => ({ default: m.OrganizationDetailsPage })),
);
const OrganizationListPage = lazy(() =>
  import('./OrganizationListPage').then((m) => ({ default: m.OrganizationListPage })),
);
const OrganizationWizardPage = lazy(() =>
  import('./OrganizationWizardPage').then((m) => ({ default: m.OrganizationWizardPage })),
);

export const OrganizationRoutes = ({ fallback }: { fallback: ReactNode }) => (
  <Routes>
    <Route index element={<OrganizationListPage />} />
    <Route path="create" element={<OrganizationWizardPage />} />
    <Route
      path=":id"
      element={
        <ByParams>
          <OrganizationDetailsPage />
        </ByParams>
      }
    />
    <Route
      path=":id/edit"
      element={
        <ByParams>
          <OrganizationWizardPage />
        </ByParams>
      }
    />
    <Route path="*" element={fallback} />
  </Routes>
);
