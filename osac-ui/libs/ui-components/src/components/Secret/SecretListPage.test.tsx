import { Route, Routes } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { ProjectSchema, Projects, SecretSchema, SecretType, Secrets } from '@osac/types';
import { wrapWithAuthInterceptor } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import SecretListPage from './SecretListPage';
import SecretRoutes from './SecretRoutes';

vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) =>
  window.setTimeout(() => callback(0), 0),
);

const myProject = create(ProjectSchema, {
  id: 'project-my-project',
  metadata: { name: 'my-project' },
});

const pullSecret = create(SecretSchema, {
  id: 'secret-1',
  metadata: { name: 'pull-creds', project: 'default' },
  type: SecretType.PULL_SECRET,
});

const createTransport = (items = [pullSecret]) => {
  let listFilter: string | undefined;

  const transport = wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(Secrets, {
        list: (req) => {
          listFilter = req.filter;
          return { items: req.filter ? [] : items, total: items.length };
        },
        get: ({ id }) => ({ object: items.find((item) => item.id === id) }),
      });
      router.service(Projects, {
        list: () => ({ items: [myProject], total: 1 }),
        get: () => ({ object: myProject }),
      });
    }),
  );

  return {
    transport,
    getListFilter: () => listFilter,
  };
};

describe('Secret editing', () => {
  const renderSecrets = (type: SecretType, path = '/secrets') =>
    renderWithProviders(
      <Routes>
        <Route path="/secrets/*" element={<SecretRoutes />} />
      </Routes>,
      {
        transport: createTransport([
          create(SecretSchema, { id: 'one', metadata: { name: 'init' }, type }),
        ]).transport,
        routerEntries: [path],
        session: { role: 'tenant-admin' },
      },
    );

  it.each([SecretType.USER_DATA, SecretType.WINDOWS_USER_DATA])(
    'disables Edit and explains the restriction on direct edit links for type %s',
    async (type) => {
      const { user, unmount } = renderSecrets(type);
      await user.click(await screen.findByRole('button', { name: 'Actions for init' }));
      const item = await screen.findByRole('menuitem', { name: 'Edit' });
      expect(item).toHaveAttribute('aria-disabled', 'true');
      await user.hover(item);
      expect(await screen.findByRole('tooltip')).toHaveTextContent('create a new secret');
      unmount();

      const details = renderSecrets(type, '/secrets/one/edit');
      expect(
        await screen.findByRole('heading', { name: 'User data secrets cannot be edited' }),
      ).toBeInTheDocument();
      expect(screen.getByText(/To change it, create a new secret/)).toBeInTheDocument();
      expect(screen.queryByRole('heading', { name: 'Edit secret' })).not.toBeInTheDocument();
      await details.user.click(screen.getByRole('button', { name: 'View secret details' }));
      const edit = await screen.findByRole('button', { name: 'Edit' });
      expect(edit).toHaveAttribute('aria-disabled', 'true');
      await details.user.click(edit);
      expect(screen.getByRole('heading', { name: 'Overview' })).toBeInTheDocument();
    },
  );

  it('still opens the edit wizard for an opaque secret', async () => {
    const { user } = renderSecrets(SecretType.OPAQUE);
    await user.click(await screen.findByRole('button', { name: 'Actions for init' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    expect(await screen.findByRole('heading', { name: 'Edit secret' })).toBeInTheDocument();
  });
});

describe('SecretListPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('renders secrets from the list API', async () => {
    const { transport } = createTransport();
    renderWithProviders(<SecretListPage />, { transport, session: { role: 'tenant-admin' } });

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'pull-creds' })).toBeInTheDocument();
    });
  });

  it('shows the type filter toggle', async () => {
    const { transport } = createTransport();
    renderWithProviders(<SecretListPage />, { transport, session: { role: 'tenant-admin' } });

    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'Type' })).toBeInTheDocument();
    });
  });

  it('shows an empty state when no secrets are returned', async () => {
    const { transport } = createTransport([]);
    renderWithProviders(<SecretListPage />, { transport, session: { role: 'tenant-admin' } });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No secrets found', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('No secrets are available yet.')).toBeInTheDocument();
  });

  it('shows a filter-specific empty state when the search matches nothing', async () => {
    const { transport } = createTransport();
    renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'tenant-admin' },
      routerEntries: ['/?search=no-such-secret'],
    });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No secrets match your filters', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(screen.getByText('Try a different project, type, or search term.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('clears search and project filters together', async () => {
    const { transport, getListFilter } = createTransport();
    const { user } = renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'tenant-admin' },
      routerEntries: ['/?project=my-project&search=no-such-secret'],
    });

    await waitFor(() => {
      expect(screen.getByRole('textbox', { name: 'Search secrets' })).toHaveValue('no-such-secret');
      expect(screen.getByRole('button', { name: /^Project/ })).toBeInTheDocument();
    });

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No secrets match your filters', level: 2 }),
      ).toBeInTheDocument();
    });

    const clearFiltersButtons = await screen.findAllByRole('button', {
      name: 'Clear all filters',
    });
    await user.click(clearFiltersButtons[0]);

    await waitFor(() => {
      expect(screen.getByRole('textbox', { name: 'Search secrets' })).toHaveValue('');
    });
    await waitFor(() => {
      expect(getListFilter()).toBeUndefined();
    });

    expect(screen.getByRole('button', { name: 'Project' })).toBeInTheDocument();
  });

  it('limits administrators to shared and system tenants and hides the project filter', async () => {
    const { transport, getListFilter } = createTransport();
    renderWithProviders(<SecretListPage />, { transport, session: { role: 'admin' } });

    await waitFor(() => {
      expect(getListFilter()).toBe('this.metadata.tenant in ["shared", "system"]');
    });

    expect(screen.queryByRole('button', { name: 'Project' })).not.toBeInTheDocument();
  });
});
