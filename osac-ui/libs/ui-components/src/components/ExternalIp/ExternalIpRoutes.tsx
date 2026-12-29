import { Route, Routes } from 'react-router-dom';

import ExternalIpCreatePage from './CreatePage/ExternalIpCreatePage';
import ExternalIpListPage from './ExternalIpListPage';

const ExternalIpRoutes = () => (
  <Routes>
    <Route index element={<ExternalIpListPage />} />
    <Route path="create" element={<ExternalIpCreatePage />} />
  </Routes>
);

export default ExternalIpRoutes;
