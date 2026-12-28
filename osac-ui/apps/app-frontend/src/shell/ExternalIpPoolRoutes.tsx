import { Route, Routes } from 'react-router-dom';

import { ExternalIpPoolCreatePage } from '@osac/ui-components/components/ExternalIpPool/ExternalIpPoolCreatePage';
import { ExternalIpPoolDetailsPage } from '@osac/ui-components/components/ExternalIpPool/ExternalIpPoolDetailsPage';
import { ExternalIpPoolsListPage } from '@osac/ui-components/components/ExternalIpPool/ExternalIpPoolsListPage';

export const ExternalIpPoolRoutes = () => (
  <Routes>
    <Route index element={<ExternalIpPoolsListPage />} />
    <Route path="create" element={<ExternalIpPoolCreatePage />} />
    <Route path=":id" element={<ExternalIpPoolDetailsPage />} />
  </Routes>
);
