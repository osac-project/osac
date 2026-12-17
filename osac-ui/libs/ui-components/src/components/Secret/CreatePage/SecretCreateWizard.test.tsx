import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { describe, expect, it } from 'vitest';

import { type Secret, Secrets } from '@osac/types';
import { wrapWithAuthInterceptor } from '@osac/ui-components/test-utils/createMockConnectTransport';

import SecretCreatePage from './SecretCreateWizard';
import { renderWithProviders } from '../../../test-utils/TestProviders';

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
      }),
    );
    const { user, container } = renderWithProviders(<SecretCreatePage />, {
      session: { role: 'admin' },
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
    await user.click(screen.getByText('SSH public key'));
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

  it('creates an admin secret in the root project without asking for a project', async () => {
    let createdSecret: Secret | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(Secrets, {
          create: ({ object }) => {
            createdSecret = object;
            return { object };
          },
        });
      }),
    );
    const { user } = renderWithProviders(<SecretCreatePage />, {
      session: { role: 'admin' },
      transport,
    });

    expect(screen.queryByRole('button', { name: 'Project' })).not.toBeInTheDocument();
    await user.type(screen.getByRole('textbox', { name: 'Name' }), 'admin-secret');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    await user.type(screen.getByRole('textbox', { name: 'Key' }), 'token');
    await user.type(screen.getByRole('textbox', { name: 'Value' }), 'secret-value');
    await user.click(screen.getByRole('button', { name: 'Next' }));

    expect(await screen.findByRole('heading', { name: 'Review' })).toBeInTheDocument();
    expect(screen.getByText('Default')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() => {
      expect(createdSecret?.metadata).toMatchObject({
        name: 'admin-secret',
        project: '',
      });
    });
  });
});
