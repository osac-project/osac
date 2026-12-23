import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { screen, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { SecretSchema } from '@osac/types';
import { TenantSchema } from '@osac/types/private';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import TenantCredentialsPage from './TenantCredentialsPage';
import TenantDetailsPage from './TenantDetailsPage';
import { TENANTS_LIST_PATH, tenantBreakglassCredentialsPath, tenantDetailsPath } from '../routes';

const TENANT_ID = 'tenant-credentials-1';
const TENANT_NAME = 'credentials-tenant';
const SECRET_ID = 'tenant-breakglass-secret';

const tenant = create(TenantSchema, {
  id: TENANT_ID,
  metadata: { name: TENANT_NAME },
  spec: { breakGlassCredentialsSecret: { id: SECRET_ID } },
});

const renderTenantDetails = (tenantObject = tenant) =>
  renderWithProviders(
    <Routes>
      <Route path="/admin/tenants/:id" element={<TenantDetailsPage />} />
    </Routes>,
    {
      apiFixtures: { tenants: [tenantObject] },
      routerEntries: [tenantDetailsPath(tenantObject.id)],
    },
  );

describe('tenant breakglass credentials', () => {
  it('links to credentials when the tenant has a breakglass secret', async () => {
    renderTenantDetails();

    const overview = await screen.findByRole('region', { name: 'Overview' });
    expect(within(overview).getByRole('link', { name: 'Credentials' })).toHaveAttribute(
      'href',
      tenantBreakglassCredentialsPath(TENANT_ID),
    );
  });

  it('shows a dash when the tenant has no breakglass secret', async () => {
    const tenantWithoutSecret = create(TenantSchema, {
      id: 'tenant-without-credentials',
      metadata: { name: 'tenant-without-credentials' },
    });
    renderTenantDetails(tenantWithoutSecret);

    const overview = await screen.findByRole('region', { name: 'Overview' });
    const group = within(overview)
      .getByText('Breakglass credentials')
      .closest('.pf-v6-c-description-list__group');

    expect(group).toHaveTextContent('—');
    expect(within(group as HTMLElement).queryByRole('link')).not.toBeInTheDocument();
  });

  it('renders the credentials page breadcrumb and card', async () => {
    renderWithProviders(
      <Routes>
        <Route
          path="/admin/tenants/:id/breakglass-credentials"
          element={<TenantCredentialsPage />}
        />
      </Routes>,
      {
        apiFixtures: {
          tenants: [tenant],
          secrets: [create(SecretSchema, { id: SECRET_ID })],
        },
        routerEntries: [tenantBreakglassCredentialsPath(TENANT_ID)],
      },
    );

    expect(
      await screen.findByRole('heading', { name: 'Breakglass credentials' }),
    ).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Tenants' })).toHaveAttribute(
      'href',
      TENANTS_LIST_PATH,
    );
    expect(screen.getByRole('link', { name: TENANT_NAME })).toHaveAttribute(
      'href',
      tenantDetailsPath(TENANT_ID),
    );
    expect(await screen.findByText('Credentials')).toBeInTheDocument();
    expect(await screen.findByText('Username')).toBeInTheDocument();
    expect(screen.getByText('Password')).toBeInTheDocument();
  });
});
