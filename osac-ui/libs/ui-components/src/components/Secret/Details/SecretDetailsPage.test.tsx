import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { Secrets as PublicSecrets } from '@osac/types';
import {
  SecretSchema as PrivateSecretSchema,
  SecretType as PrivateSecretType,
  Secrets as PrivateSecrets,
} from '@osac/types/private';
import { wrapWithAuthInterceptor } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import SecretDetailsPage from './SecretDetailsPage';

describe('SecretDetailsPage', () => {
  it('keeps a tenant protected Secret unavailable through the public API', async () => {
    let getId: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PublicSecrets, {
          get: ({ id }) => {
            getId = id;
            return {};
          },
        });
      }),
    );
    renderWithProviders(
      <Routes>
        <Route path="/secrets/:id" element={<SecretDetailsPage />} />
      </Routes>,
      {
        session: { role: 'tenant-admin' },
        routerEntries: ['/secrets/protected-secret'],
        transport,
      },
    );

    expect(await screen.findByRole('heading', { name: 'Resource not found' })).toBeInTheDocument();
    expect(getId).toBe('protected-secret');
  });

  it('loads and deletes an admin Secret through the private API', async () => {
    const secret = create(PrivateSecretSchema, {
      id: 'secret-1',
      metadata: { name: 'admin-secret', tenant: 'tenant-a', project: 'system' },
      type: PrivateSecretType.OPAQUE,
      data: { token: new TextEncoder().encode('secret-value') },
    });
    let getId: string | undefined;
    let deleteId: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          get: ({ id }) => {
            getId = id;
            return { object: secret };
          },
          delete: ({ id }) => {
            deleteId = id;
            return { object: secret };
          },
        });
      }),
    );
    const { user } = renderWithProviders(
      <Routes>
        <Route path="/secrets/:id" element={<SecretDetailsPage />} />
        <Route path="/secrets" element={<h1>Secrets list</h1>} />
      </Routes>,
      {
        session: { role: 'admin' },
        routerEntries: ['/secrets/secret-1'],
        transport,
      },
    );

    expect(await screen.findByRole('heading', { name: 'admin-secret' })).toBeInTheDocument();
    expect(getId).toBe('secret-1');
    await user.click(screen.getByRole('button', { name: 'Delete' }));
    const dialog = await screen.findByRole('dialog');
    await user.click(within(dialog).getByRole('button', { name: 'Delete' }));

    await waitFor(() => expect(deleteId).toBe('secret-1'));
    expect(await screen.findByRole('heading', { name: 'Secrets list' })).toBeInTheDocument();
  });
});
