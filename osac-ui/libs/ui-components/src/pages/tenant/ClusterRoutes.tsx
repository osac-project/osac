import { Navigate, Route, Routes } from 'react-router-dom';

import { ClusterDetailsPage } from '@osac/ui-components/components/Cluster/ClusterDetailsPage';
import { ClustersPage } from '@osac/ui-components/components/Cluster/ClustersPage';
import ClusterCreatePage from '@osac/ui-components/components/Cluster/CreateWizard/ClusterCreatePage';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import { useSession } from '@osac/ui-components/hooks/use-session';

export const ClusterRoutes = () => {
  const { role } = useSession();
  const readOnly = role === 'admin';
  return (
    <Routes>
      <Route
        index
        element={
          readOnly ? (
            <Navigate replace to="/admin/infrastructure/add-on-operators" />
          ) : (
            <ClustersPage />
          )
        }
      />
      <Route
        path={readOnly ? 'create/*' : 'create'}
        element={readOnly ? <UnauthorizedErrorState headingLevel="h1" /> : <ClusterCreatePage />}
      />
      <Route path=":clusterId" element={<ClusterDetailsPage readOnly={readOnly} />} />
    </Routes>
  );
};
