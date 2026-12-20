import { Route, Routes } from 'react-router-dom';

import { Tenants } from '@osac/types/private';
import UnauthorizedErrorState from '@osac/ui-components/components/Resource/UnauthorizedErrorState';
import TenantDetailsPage from '@osac/ui-components/components/Tenant/DetailsPage/TenantDetailsPage';
import TenantCreatePage from '@osac/ui-components/components/Tenant/TenantCreatePage/TenantCreatePage';
import TenantEditPage from '@osac/ui-components/components/Tenant/TenantEditPage';
import TenantListPage from '@osac/ui-components/components/Tenant/TenantListPage';
import { usePermissions } from '@osac/ui-components/hooks/use-permissions';

export const TenantRoutes = () => {
  const { allowed } = usePermissions(Tenants, 'list');

  if (!allowed) {
    return <UnauthorizedErrorState headingLevel="h1" />;
  }

  return (
    <Routes>
      <Route index element={<TenantListPage />} />
      <Route path="create" element={<TenantCreatePage />} />
      <Route path=":id" element={<TenantDetailsPage />} />
      <Route path=":id/edit" element={<TenantEditPage />} />
    </Routes>
  );
};
