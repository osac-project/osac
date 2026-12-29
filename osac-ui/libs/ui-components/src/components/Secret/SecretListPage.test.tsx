import { create } from '@bufbuild/protobuf';
import { createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  ProjectSchema,
  Projects,
  Secrets as PublicSecrets,
  SecretSchema,
  SecretType,
} from '@osac/types';
import {
  ProjectSchema as PrivateProjectSchema,
  Projects as PrivateProjects,
  SecretSchema as PrivateSecretSchema,
  SecretType as PrivateSecretType,
  Secrets as PrivateSecrets,
  TenantSchema as PrivateTenantSchema,
  Tenants as PrivateTenants,
} from '@osac/types/private';
import { wrapWithAuthInterceptor } from '@osac/ui-components/test-utils/createMockConnectTransport';
import { renderWithProviders } from '@osac/ui-components/test-utils/TestProviders';

import SecretListPage from './SecretListPage';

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
      router.service(PublicSecrets, {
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

  it('lists an admin owner system project through the private Secrets service', async () => {
    const tenant = create(PrivateTenantSchema, {
      id: 'tenant-a',
      metadata: { name: 'Tenant A' },
    });
    const secret = create(PrivateSecretSchema, {
      id: 'admin-secret',
      metadata: { name: 'admin-secret', tenant: 'tenant-a', project: 'system' },
      type: PrivateSecretType.OPAQUE,
    });
    const systemProject = create(PrivateProjectSchema, {
      id: 'project-tenant-a-system',
      metadata: { name: 'system', tenant: 'tenant-a' },
    });
    let listFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          list: (request) => {
            listFilter = request.filter;
            return { items: [secret], total: 1, size: 1 };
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
    renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'admin' },
      routerEntries: ['/?tenant=tenant-a&tenantProject=system'],
    });

    await waitFor(() => {
      expect(listFilter).toBe(
        'this.metadata.tenant == "tenant-a" && this.metadata.project == "system"',
      );
      expect(screen.getByRole('link', { name: 'admin-secret' })).toBeInTheDocument();
    });
    expect(screen.getByText('Tenant A')).toBeInTheDocument();
  });

  it('lists shared and system tenant Secrets through the private service by default', async () => {
    let listFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          list: (request) => {
            listFilter = request.filter;
            return { items: [], total: 0, size: 0 };
          },
        });
        router.service(PrivateTenants, { list: () => ({ items: [], total: 0 }) });
      }),
    );
    renderWithProviders(<SecretListPage />, { transport, session: { role: 'admin' } });

    await waitFor(() => {
      expect(listFilter).toBe('this.metadata.tenant in ["shared", "system"]');
    });
  });

  it.each([
    { tenantId: 'shared', tenantName: 'Shared tenant' },
    { tenantId: 'system', tenantName: 'System tenant' },
  ])('lets admins filter Secrets by the $tenantId tenant', async ({ tenantId, tenantName }) => {
    const tenants = [
      create(PrivateTenantSchema, { id: 'tenant-a', metadata: { name: 'Tenant A' } }),
      create(PrivateTenantSchema, { id: 'shared', metadata: { name: 'Shared tenant' } }),
      create(PrivateTenantSchema, { id: 'system', metadata: { name: 'System tenant' } }),
    ];
    let listFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          list: (request) => {
            listFilter = request.filter;
            return { items: [], total: 0, size: 0 };
          },
        });
        router.service(PrivateTenants, {
          list: () => ({ items: tenants, total: tenants.length, size: tenants.length }),
        });
        router.service(PrivateProjects, {
          list: () => ({ items: [], total: 0, size: 0 }),
        });
      }),
    );
    const { user } = renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'admin' },
    });

    await user.click(screen.getByRole('button', { name: /^Tenant/ }));
    await user.click(await screen.findByRole('checkbox', { name: tenantName }));

    await waitFor(() => {
      expect(listFilter).toBe(`this.metadata.tenant == "${tenantId}"`);
    });
  });

  it('filters admin Secrets by a selected tenant project, including Root', async () => {
    const tenant = create(PrivateTenantSchema, {
      id: 'tenant-a',
      metadata: { name: 'Tenant A' },
    });
    const projects = [
      create(PrivateProjectSchema, {
        id: 'project-tenant-a-system',
        metadata: { name: 'system', tenant: 'tenant-a' },
      }),
      create(PrivateProjectSchema, {
        id: 'project-tenant-a-work',
        metadata: { name: 'work', tenant: 'tenant-a' },
      }),
      create(PrivateProjectSchema, {
        id: 'project-shared-apps',
        metadata: { name: 'shared-apps', tenant: 'shared' },
      }),
    ];
    let projectListFilter: string | undefined;
    let listFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          list: (request) => {
            listFilter = request.filter;
            return { items: [], total: 0, size: 0 };
          },
        });
        router.service(PrivateTenants, {
          list: () => ({ items: [tenant], total: 1, size: 1 }),
        });
        router.service(PrivateProjects, {
          list: (request) => {
            projectListFilter = request.filter;
            return { items: projects, total: projects.length, size: projects.length };
          },
        });
      }),
    );
    const { user } = renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'admin' },
      routerEntries: ['/?tenant=tenant-a'],
    });

    await waitFor(() => {
      expect(projectListFilter).toBe('this.metadata.tenant == "tenant-a"');
    });
    await user.click(screen.getByRole('button', { name: 'Project' }));
    expect(screen.queryByRole('checkbox', { name: 'shared-apps' })).not.toBeInTheDocument();
    await user.click(await screen.findByRole('checkbox', { name: 'work' }));

    await waitFor(() => {
      expect(listFilter).toBe(
        'this.metadata.tenant == "tenant-a" && this.metadata.project == "work"',
      );
    });

    await user.click(screen.getByRole('checkbox', { name: 'Root' }));
    await waitFor(() => {
      expect(listFilter).toBe('this.metadata.tenant == "tenant-a" && this.metadata.project == ""');
    });
  });

  it('clears the admin project filter when changing tenants', async () => {
    const tenants = [
      create(PrivateTenantSchema, { id: 'tenant-a', metadata: { name: 'Tenant A' } }),
      create(PrivateTenantSchema, { id: 'shared', metadata: { name: 'Shared tenant' } }),
    ];
    const project = create(PrivateProjectSchema, {
      id: 'project-tenant-a-work',
      metadata: { name: 'work', tenant: 'tenant-a' },
    });
    let listFilter: string | undefined;
    let projectListFilter: string | undefined;
    const transport = wrapWithAuthInterceptor(
      createRouterTransport((router) => {
        router.service(PrivateSecrets, {
          list: (request) => {
            listFilter = request.filter;
            return { items: [], total: 0, size: 0 };
          },
        });
        router.service(PrivateTenants, {
          list: () => ({ items: tenants, total: tenants.length, size: tenants.length }),
        });
        router.service(PrivateProjects, {
          list: (request) => {
            projectListFilter = request.filter;
            return { items: [project], total: 1, size: 1 };
          },
        });
      }),
    );
    const { user } = renderWithProviders(<SecretListPage />, {
      transport,
      session: { role: 'admin' },
      routerEntries: ['/?tenant=tenant-a&tenantProject=work'],
    });

    await waitFor(() => {
      expect(listFilter).toBe(
        'this.metadata.tenant == "tenant-a" && this.metadata.project == "work"',
      );
    });
    await user.click(screen.getByRole('button', { name: /^Tenant/ }));
    await user.click(await screen.findByRole('checkbox', { name: 'Shared tenant' }));

    await waitFor(() => {
      expect(listFilter).toBe('this.metadata.tenant == "shared"');
      expect(projectListFilter).toBe('this.metadata.tenant == "shared"');
    });
  });
});
