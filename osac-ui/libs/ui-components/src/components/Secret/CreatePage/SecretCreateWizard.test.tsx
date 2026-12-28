import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { ProjectSchema, Projects, type Secret, SecretType, Secrets } from '@osac/types';
import {
  ProjectSchema as PrivateProjectSchema,
  Projects as PrivateProjects,
  type Secret as PrivateSecret,
  SecretSchema as PrivateSecretSchema,
  SecretType as PrivateSecretType,
  Secrets as PrivateSecrets,
  TenantSchema as PrivateTenantSchema,
  Tenants as PrivateTenants,
} from '@osac/types/private';
import { wrapWithAuthInterceptor } from '@osac/ui-components/test-utils/createMockConnectTransport';

import SecretCreatePage from './SecretCreateWizard';
import { renderWithProviders } from '../../../test-utils/TestProviders';

const rootProject = create(ProjectSchema, {
  id: 'root-project',
  metadata: { name: '' },
});

describe('SecretCreatePage', () => {
  it('submits an uploaded SSH public key with its CRLF unchanged', async () => {
    let createdSecret: Secret | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(Secrets, {
          create: ({ object }) => {
            createdSecret = object;
            return { object };
          },
        });
        router.service(Projects, {
          list: () => ({ items: [rootProject], total: 1, size: 1 }),
        });
      }),
    );
    const { user, container } = renderWithProviders(<SecretCreatePage />, {
      session: { role: 'tenant-admin' },
      transport,
    });
    const key =
      'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGrRFhQBMYKR1oMYGEQ6oldeLBJiqrGGwBIsNpSfXiqu user@host\r\n';
    const bytes = new TextEncoder().encode(key);
    const file = new File([bytes], 'id_ed25519.pub', { type: 'text/plain' });
    Object.defineProperty(file, 'arrayBuffer', {
      value: () => Promise.resolve(bytes.slice().buffer),
    });

    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'ssh-secret');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Secret type' }));
    await user.click(screen.getByRole('option', { name: /^SSH public key/ }));
    await user.click(screen.getByRole('radio', { name: 'Upload file' }));
    const fileInput = container.querySelector('input[type="file"]');
    expect(fileInput).not.toBeNull();
    await user.upload(fileInput as HTMLInputElement, file);
    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('heading', { name: 'Review' })).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(Array.from(createdSecret?.data.public_key ?? [])).toEqual(Array.from(bytes));
    });
  });

  it('creates an admin Secret in a tenant system project through the private API', async () => {
    const tenant = create(PrivateTenantSchema, {
      id: 'tenant-a',
      metadata: { name: 'Tenant A' },
    });
    const systemProject = create(PrivateProjectSchema, {
      id: 'project-tenant-a-system',
      metadata: { name: 'system', tenant: 'tenant-a' },
    });
    let createdSecret: PrivateSecret | undefined;
    let projectFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          create: ({ object }) => {
            createdSecret = object;
            return { object };
          },
        });
        router.service(PrivateTenants, {
          list: () => ({ items: [tenant], total: 1, size: 1 }),
        });
        router.service(PrivateProjects, {
          list: (request) => {
            projectFilter = request.filter;
            return { items: [systemProject], total: 1, size: 1 };
          },
        });
      }),
    );
    const { user } = renderWithProviders(<SecretCreatePage />, {
      session: { role: 'admin' },
      transport,
    });

    await user.click(screen.getByRole('button', { name: 'Tenant' }));
    await user.click(await screen.findByRole('option', { name: 'Tenant A' }));
    await user.click(screen.getByRole('button', { name: 'Project' }));
    await user.click(await screen.findByRole('option', { name: 'system' }));
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'admin-secret');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.type(screen.getByRole('textbox', { name: 'Key' }), 'token');
    await user.type(screen.getByRole('textbox', { name: 'Value' }), 'secret-value');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByRole('heading', { name: 'Review' })).toBeInTheDocument();
    expect(screen.getByText('system')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(createdSecret?.metadata).toMatchObject({
        name: 'admin-secret',
        tenant: 'tenant-a',
        project: 'system',
      });
    });
    expect(projectFilter).toContain('this.metadata.tenant == "tenant-a"');
  });

  it('loads and updates an admin Secret through the private API', async () => {
    const secret = create(PrivateSecretSchema, {
      id: 'secret-1',
      metadata: { name: 'admin-secret', tenant: 'tenant-a', project: 'system' },
      type: PrivateSecretType.OPAQUE,
      data: { token: new TextEncoder().encode('old-value') },
    });
    let updatedSecret: PrivateSecret | undefined;
    const tenant = create(PrivateTenantSchema, {
      id: 'tenant-a',
      metadata: { name: 'Tenant A' },
    });
    const systemProject = create(PrivateProjectSchema, {
      id: 'project-tenant-a-system',
      metadata: { name: 'system', tenant: 'tenant-a' },
    });
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          get: () => ({ object: secret }),
          update: ({ object }) => {
            updatedSecret = object;
            return { object };
          },
        });
        router.service(PrivateTenants, {
          list: () => ({ items: [tenant], total: 1, size: 1 }),
        });
        router.service(PrivateProjects, {
          list: () => ({ items: [systemProject], total: 1, size: 1 }),
        });
      }),
    );
    const { user } = renderWithProviders(
      <Routes>
        <Route path="/secrets/:id/edit" element={<SecretCreatePage />} />
      </Routes>,
      {
        session: { role: 'admin' },
        routerEntries: ['/secrets/secret-1/edit'],
        transport,
      },
    );

    await waitFor(() => {
      expect(screen.getByRole('textbox', { name: 'Name' })).toHaveValue('admin-secret');
    });
    await user.click(screen.getByRole('button', { name: 'Next' }));
    const valueField = screen.getByRole('textbox', { name: 'Value' });
    await user.clear(valueField);
    await user.type(valueField, 'updated-value');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Edit' }));

    await waitFor(() => {
      expect(updatedSecret?.id).toBe('secret-1');
      expect(Array.from(updatedSecret?.data.token ?? [])).toEqual(
        Array.from(new TextEncoder().encode('updated-value')),
      );
    });
  });
});

describe('Windows user-data creation', () => {
  it.each(['paste', 'upload'] as const)('creates Windows userdata from %s', async (mode) => {
    let createdSecret: Secret | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(Secrets, {
          create: ({ object }) => {
            createdSecret = object;
            return { object };
          },
        });
        router.service(Projects, {
          list: () => ({ items: [rootProject], total: 1, size: 1 }),
        });
      }),
    );
    const { user, container } = renderWithProviders(<SecretCreatePage />, {
      transport,
      session: { role: 'tenant-admin' },
    });
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'windows-init');
    await user.click(screen.getByRole('button', { name: 'Next' }));
    await user.click(screen.getByRole('button', { name: 'Secret type' }));
    await user.click(screen.getByRole('option', { name: /Windows user data/ }));

    const content = '<unattend>café</unattend>';
    if (mode === 'paste') {
      await user.click(screen.getByRole('textbox', { name: 'Windows user data' }));
      await user.paste(content);
    } else {
      await user.click(screen.getByRole('radio', { name: 'Upload file' }));
      const input = container.querySelector<HTMLInputElement>('input[type="file"]');
      if (!input) {
        throw new Error('Secret upload input is missing');
      }
      const file = new File([content], 'Unattend.xml', { type: 'application/xml' });
      // jsdom does not implement Blob.arrayBuffer; read the actual fixture bytes.
      Object.defineProperty(file, 'arrayBuffer', {
        value: () =>
          new Promise<ArrayBuffer>((resolve, reject) => {
            const reader = new FileReader();
            reader.onload = () => resolve(reader.result as ArrayBuffer);
            reader.onerror = () => reject(reader.error ?? new Error('Failed to read fixture file'));
            reader.readAsArrayBuffer(file);
          }),
      });
      await user.upload(input, file);
      await waitFor(() =>
        expect(screen.getByRole('textbox', { name: 'Windows user data' })).toHaveValue(content),
      );
    }

    await user.click(screen.getByRole('button', { name: 'Next' }));
    expect(await screen.findByRole('heading', { name: 'Review' })).toBeInTheDocument();
    expect(screen.getByText('Windows user data')).toBeInTheDocument();
    expect(screen.queryByText(content)).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(createdSecret?.type).toBe(SecretType.WINDOWS_USER_DATA));
    if (!createdSecret) {
      throw new Error('Secret creation request was not received');
    }
    expect(Object.keys(createdSecret.data)).toEqual(['userdata']);
    expect(Array.from(createdSecret.data.userdata)).toEqual(
      Array.from(new TextEncoder().encode(content)),
    );
  });
});
