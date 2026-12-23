import { Route, Routes } from 'react-router-dom';

import { ExternalIpPoolCreatePage } from './ExternalIpPoolCreatePage';
import { ExternalIpPoolDetailsPage } from './ExternalIpPoolDetailsPage';
import { ExternalIpPoolsListPage } from './ExternalIpPoolsListPage';

export const ExternalIpPoolRoutes = () => (
  <Routes>
    <Route index element={<ExternalIpPoolsListPage />} />
    <Route path="create" element={<ExternalIpPoolCreatePage />} />
    <Route path=":id" element={<ExternalIpPoolDetailsPage />} />
  </Routes>
);
