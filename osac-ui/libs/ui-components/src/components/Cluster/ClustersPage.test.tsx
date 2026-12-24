import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport, createRouterTransport } from '@connectrpc/connect';
import { act, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  AddOnOperatorInstallState,
  Capabilities,
  type Cluster,
  ClusterCatalogItemSchema,
  ClusterSchema,
  ClusterVersionSchema,
  ClusterVersionState,
  ClusterVersions,
  Clusters,
  type ClustersListRequest,
  ProjectSchema,
  ProjectState,
  Projects,
  SelfSubjectAccessReviews,
} from '@osac/types';
import { cel } from '@osac/ui-components/api/cel';
import { CLUSTER_VERSION_ALL_STATES_LIST_FILTER } from '@osac/ui-components/components/Cluster/cluster-versions';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';

import { ClustersPage } from './ClustersPage';
import { buildClusterListFilter } from './ListPage/cluster-list-filter';
import { SessionProvider } from '../../hooks/use-session';
import { wrapWithAuthInterceptor } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const renderClustersPage = (transport: Transport, routerEntries?: string[]) =>
  renderWithProviders(
    <SessionProvider role="tenant-user" username="test-user" tenantId="test-tenant">
      <ClustersPage />
    </SessionProvider>,
    { transport, routerEntries },
  );

const makeCluster = (id: string, versionName: string): Cluster =>
  create(ClusterSchema, {
    id,
    metadata: { name: id },
    spec: { version: { id: versionName, name: versionName } },
    status: { observedVersion: versionName === 'v4.15' ? '4.15.0' : '4.17.0' },
  });

const defaultProject = create(ProjectSchema, {
  id: 'p-default',
  metadata: { name: 'default' },
  spec: { title: 'Default' },
  status: { state: ProjectState.ACTIVE },
});

const clusterVersions = [
  create(ClusterVersionSchema, {
    id: 'v4.17',
    metadata: { name: 'v4.17' },
    spec: { version: '4.17.0', state: ClusterVersionState.ACTIVE, enabled: true },
  }),
  create(ClusterVersionSchema, {
    id: 'v4.15',
    metadata: { name: 'v4.15' },
    spec: { version: '4.15.0', state: ClusterVersionState.OBSOLETE, enabled: false },
  }),
];

const createTransport = (
  clusters: Cluster[],
  versions = clusterVersions,
  versionListGate?: Promise<void>,
) => {
  let clusterListFilter: string | undefined;
  let clusterListRequests = 0;
  const capturedVersionFilters: string[] = [];

  const transport = wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(Capabilities, {
        get: () => ({ enabledServices: [] }),
      });
      router.service(SelfSubjectAccessReviews, {
        create: () => ({ object: { status: { allowed: true } } }),
      });
      router.service(Clusters, {
        list: (req) => {
          clusterListRequests += 1;
          if (req.limit === 0) {
            return { items: [], total: clusters.length };
          }
          clusterListFilter = req.filter;
          return { items: clusters, total: clusters.length };
        },
        get: ({ id }) => ({ object: clusters.find((cluster) => cluster.id === id) }),
        create: (req) => ({ object: { id: 'cluster-new', ...req.object } }),
      });
      router.service(ClusterVersions, {
        list: async (req) => {
          await versionListGate;
          capturedVersionFilters.push(req.filter ?? '');
          if (
            req.filter?.includes('this.metadata.name in') ||
            req.filter === CLUSTER_VERSION_ALL_STATES_LIST_FILTER
          ) {
            const offset = req.offset ?? 0;
            return {
              items: req.limit ? versions.slice(offset, offset + req.limit) : versions,
              total: versions.length,
            };
          }
          return {
            items: versions.filter(
              (version) =>
                version.spec?.state === ClusterVersionState.ACTIVE && version.spec?.enabled,
            ),
            total: 1,
          };
        },
        get: ({ id }) => ({
          object: versions.find((version) => version.id === id) ?? versions[0],
        }),
      });
      router.service(Projects, {
        list: () => ({
          items: [defaultProject],
          total: 1,
        }),
      });
    }),
  );

  return {
    transport,
    getClusterListFilter: () => clusterListFilter,
    getClusterListRequests: () => clusterListRequests,
    getCapturedVersionFilters: () => capturedVersionFilters,
  };
};

describe('ClustersPage', () => {
  it('sends a CEL filter when filtering clusters by status', async () => {
    const { transport, getClusterListFilter } = createTransport([makeCluster('c-active', 'v4.17')]);
    const { user } = renderClustersPage(transport);

    await screen.findByText('OpenShift 4.17.0');

    await user.click(screen.getByRole('button', { name: 'Status' }));
    await user.click(screen.getByRole('checkbox', { name: 'Ready' }));

    const expected = buildClusterListFilter(undefined, { status: ['ready'] });

    await waitFor(() => {
      expect(getClusterListFilter()).toBe(expected);
    });
  });

  it('applies a catalog name from the URL to the observed version', async () => {
    const { transport, getClusterListFilter } = createTransport([
      makeCluster('c-obsolete', 'v4.15'),
      makeCluster('c-active', 'v4.17'),
    ]);
    const expected = buildClusterListFilter(undefined, { observedVersions: ['4.15.0'] });

    renderClustersPage(transport, ['/?clusterVersion=v4.15']);

    await waitFor(() => {
      expect(getClusterListFilter()).toBe(expected);
    });
  });

  it('loads clusters while selected version metadata is pending', async () => {
    let releaseVersions = () => {};
    const versionListGate = new Promise<void>((resolve) => {
      releaseVersions = resolve;
    });
    const { transport, getClusterListRequests, getClusterListFilter } = createTransport(
      [makeCluster('c-active', 'v4.17')],
      clusterVersions,
      versionListGate,
    );

    renderClustersPage(transport, ['/?clusterVersion=v4.17']);

    await waitFor(() => expect(getClusterListRequests()).toBeGreaterThan(0));
    releaseVersions();
    await waitFor(() =>
      expect(getClusterListFilter()).toBe(
        buildClusterListFilter(undefined, { observedVersions: ['4.17.0'] }),
      ),
    );
  });

  it('resolves a selected version beyond the first catalog page', async () => {
    const versions = Array.from({ length: 101 }, (_, index) =>
      create(ClusterVersionSchema, {
        id: `v4.${index}`,
        metadata: { name: `v4.${index}` },
        spec: { version: `4.${index}.0`, state: ClusterVersionState.ACTIVE, enabled: true },
      }),
    );
    const { transport, getClusterListFilter, getCapturedVersionFilters } = createTransport(
      [makeCluster('c-active', 'v4.17')],
      versions,
    );

    renderClustersPage(transport, ['/?clusterVersion=v4.100']);

    await waitFor(() => {
      expect(getClusterListFilter()).toBe('this.status.observed_version in ["4.100.0"]');
    });
    expect(getCapturedVersionFilters()).toEqual([
      CLUSTER_VERSION_ALL_STATES_LIST_FILTER,
      CLUSTER_VERSION_ALL_STATES_LIST_FILTER,
    ]);
  });

  it('sends a CEL filter when filtering clusters by cluster version', async () => {
    const { transport, getClusterListFilter } = createTransport([makeCluster('c-active', 'v4.17')]);
    const { user } = renderClustersPage(transport);

    await screen.findByText('OpenShift 4.17.0');

    await user.click(screen.getByRole('button', { name: 'Cluster version' }));
    await user.click(screen.getByRole('checkbox', { name: 'OpenShift 4.17.0' }));

    const expected = buildClusterListFilter(undefined, { observedVersions: ['4.17.0'] });

    await waitFor(() => {
      expect(getClusterListFilter()).toBe(expected);
    });
  });

  it('sends a CEL filter when filtering clusters by search', async () => {
    const { transport, getClusterListFilter } = createTransport([makeCluster('c-active', 'v4.17')]);
    const { user } = renderClustersPage(transport);

    await screen.findByText('OpenShift 4.17.0');

    const searchInput = screen.getByRole('textbox', { name: 'Filter clusters by name' });
    await user.type(searchInput, 'c-active');

    const expected = buildClusterListFilter(undefined, { search: 'c-active' });

    await waitFor(() => {
      expect(getClusterListFilter()).toBe(expected);
    });
  });

  it('joins lifecycle metadata by observed semver instead of desired catalog reference', async () => {
    const desiredActive = makeCluster('c-mismatch', 'v4.17');
    if (!desiredActive.status) {
      throw new Error('Expected status');
    }
    desiredActive.status.observedVersion = '4.15.0';
    const { transport } = createTransport([desiredActive]);
    renderClustersPage(transport);

    expect(await screen.findByText('OpenShift 4.15.0')).toBeInTheDocument();
    expect(screen.getByText('Obsolete')).toBeInTheDocument();
    expect(screen.queryByText('Active')).not.toBeInTheDocument();
  });

  it('filters on the observed version while an upgrade targets another version', async () => {
    const upgrading = makeCluster('c-upgrading', 'v4.17');
    if (!upgrading.status) {
      throw new Error('Expected status');
    }
    upgrading.status.observedVersion = '4.15.0';
    const { transport, getClusterListFilter } = createTransport([upgrading]);
    renderClustersPage(transport, ['/?clusterVersion=v4.15']);

    await screen.findByText('c-upgrading');
    expect(screen.getAllByText('OpenShift 4.15.0')).toHaveLength(2);
    await waitFor(() => {
      expect(getClusterListFilter()).toBe('this.status.observed_version in ["4.15.0"]');
    });
  });

  it('clears project, status, cluster version, and search filters together', async () => {
    const { transport, getClusterListFilter } = createTransport([makeCluster('c-active', 'v4.17')]);
    const criteriaFilter = buildClusterListFilter(undefined, {
      search: 'nomatch',
      status: ['ready'],
      observedVersions: ['4.17.0'],
    });
    const expected = cel<Cluster>((builder) =>
      builder.and(
        cel<Cluster>((filter) => filter.field('metadata.project').isIn(['default'])),
        criteriaFilter,
      ),
    );

    const { user } = renderClustersPage(transport, [
      '/?project=default&status=ready&clusterVersion=v4.17&search=nomatch',
    ]);

    await waitFor(() => {
      expect(getClusterListFilter()).toBe(expected);
    });

    expect(screen.getByRole('button', { name: /^Project/ })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: /^Status/ })).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByRole('button', { name: /^Cluster version/ })).toBeInTheDocument();
    });
    expect(screen.getByRole('textbox', { name: 'Filter clusters by name' })).toHaveValue('nomatch');

    await user.click(screen.getByRole('button', { name: 'Clear all filters' }));

    await waitFor(() => {
      expect(getClusterListFilter()).toBeUndefined();
    });

    expect(screen.getByRole('button', { name: 'Project' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Status' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Cluster version' })).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Filter clusters by name' })).toHaveValue('');
  });
});

describe('Authorized cluster operator inspection', () => {
  afterEach(() => localStorage.removeItem(getViewTypePrefKey('clusters-list')));

  const failure = create(ClusterSchema, {
    id: 'last-cluster',
    metadata: { name: 'last-cluster', tenant: 'tenant-a' },
    spec: { catalogItem: { id: 'permitted', name: 'GPU catalog' } },
    status: {
      addOnOperators: [
        { name: 'gpu-driver', state: AddOnOperatorInstallState.FAILED },
        { name: 'node-discovery', state: AddOnOperatorInstallState.INSTALLED },
      ],
    },
  });

  it('pages through server results and filters before paging to find a later failure', async () => {
    localStorage.setItem(getViewTypePrefKey('clusters-list'), 'list');
    const clusters = [
      ...Array.from({ length: 10 }, (_, index) => {
        const id = `cluster-${index + 1}`;
        return create(ClusterSchema, {
          id,
          metadata: { name: id, tenant: 'tenant-a' },
          spec: { catalogItem: failure.spec?.catalogItem },
        });
      }),
      failure,
    ];
    const tenantScope =
      'this.metadata.tenant == "tenant-a" && this.spec.catalog_item.id in ["permitted"]';
    const failureFilter = `${tenantScope} && this.status.add_on_operators.exists(operator, operator.state == 4)`;
    const list = vi.fn((req: ClustersListRequest) => {
      const matches = req.filter === failureFilter ? [failure] : clusters;
      const offset = req.offset ?? 0;
      const items = matches.slice(offset, offset + (req.limit ?? matches.length));
      return { items, total: matches.length };
    });
    const { user } = renderWithProviders(<ClustersPage />, {
      session: { role: 'tenant-admin', tenantId: 'tenant-a' },
      apiFixtures: { clusterCatalogItems: [create(ClusterCatalogItemSchema, { id: 'permitted' })] },
      transportOverrides: { onClusterList: list },
    });

    await screen.findByRole('link', { name: 'cluster-1' });
    expect(screen.getByText('11', { selector: 'b' })).toBeInTheDocument();
    expect(screen.queryByText('gpu-driver')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: /next page/i }));
    expect(await screen.findByText('gpu-driver')).toBeInTheDocument();
    expect(list).toHaveBeenLastCalledWith(expect.objectContaining({ limit: 10, offset: 10 }));
    const failureRow = screen.getByRole('row', { name: /last-cluster/ });
    expect(within(failureRow).getByText('Failed')).toBeInTheDocument();
    expect(within(failureRow).getByText('GPU catalog')).toBeInTheDocument();
    expect(within(failureRow).queryByText('node-discovery')).not.toBeInTheDocument();
    expect(within(failureRow).getByRole('link', { name: 'last-cluster' })).toHaveAttribute(
      'href',
      '/clusters/last-cluster',
    );

    await user.click(screen.getByRole('checkbox', { name: 'Operator failures only' }));
    await waitFor(() =>
      expect(list).toHaveBeenLastCalledWith(
        expect.objectContaining({ filter: failureFilter, limit: 10, offset: 0 }),
      ),
    );
    expect(await screen.findByText('gpu-driver')).toBeInTheDocument();
    expect(screen.getByText('1', { selector: 'b' })).toBeInTheDocument();
  });

  it('intersects the tenant and all authorized catalog pages in the server query', async () => {
    const outsideTenant = create(ClusterSchema, {
      id: 'outside-tenant',
      metadata: { name: 'outside-tenant', tenant: 'tenant-b' },
      spec: failure.spec,
      status: failure.status,
    });
    const outsideCatalog = create(ClusterSchema, {
      id: 'outside-catalog',
      metadata: { name: 'outside-catalog', tenant: 'tenant-a' },
      spec: { catalogItem: { id: 'restricted', name: 'Restricted catalog' } },
      status: failure.status,
    });
    const catalog = vi.fn(({ offset }: { offset?: number }) => ({
      items: [
        create(ClusterCatalogItemSchema, { id: offset === 1 ? 'permitted' : 'other-permitted' }),
      ],
      total: 2,
      size: 1,
    }));
    const list = vi.fn(({ filter }: ClustersListRequest) => {
      const tenantScoped = filter?.includes('this.metadata.tenant == "tenant-a"');
      const catalogScoped = filter?.includes(
        'this.spec.catalog_item.id in ["other-permitted", "permitted"]',
      );
      const items = [
        failure,
        ...(!tenantScoped ? [outsideTenant] : []),
        ...(!catalogScoped ? [outsideCatalog] : []),
      ];
      return { items, total: items.length };
    });
    renderWithProviders(<ClustersPage />, {
      session: { role: 'tenant-admin', tenantId: 'tenant-a' },
      transportOverrides: { onClusterList: list, onClusterCatalogItemList: catalog },
    });

    expect(await screen.findByRole('link', { name: 'last-cluster' })).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'outside-tenant' })).not.toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'outside-catalog' })).not.toBeInTheDocument();
    expect(catalog.mock.calls.map(([request]) => request.offset)).toEqual([0, 1]);
    expect(list).toHaveBeenCalledTimes(1);
    expect(screen.getByText('1', { selector: 'b' })).toBeInTheDocument();
  });

  it('does not query clusters or catalog items when the server denies List', async () => {
    const list = vi.fn();
    const catalog = vi.fn();
    renderWithProviders(<ClustersPage />, {
      session: { role: 'tenant-admin' },
      transportOverrides: {
        onClusterList: list,
        onClusterCatalogItemList: catalog,
        onSelfSubjectAccessReview: () => ({ object: { status: { allowed: false } } }),
      },
    });
    expect(await screen.findByRole('heading', { name: 'Unauthorized' })).toBeInTheDocument();
    expect(list).not.toHaveBeenCalled();
    expect(catalog).not.toHaveBeenCalled();
  });

  it('announces a list error and retries into an empty state', async () => {
    let release = () => {};
    const pending = new Promise<void>((resolve) => {
      release = resolve;
    });
    const list = vi.fn(async () => {
      if (list.mock.calls.length === 1) {
        await pending;
        throw new ConnectError('clusters unavailable', Code.Unavailable);
      }
      return { items: [], total: 0 };
    });
    const { user } = renderWithProviders(<ClustersPage />, {
      session: { role: 'tenant-user' },
      transportOverrides: { onClusterList: list },
    });
    expect(await screen.findByRole('progressbar')).toBeInTheDocument();
    act(release);
    expect(await screen.findByRole('alert')).toHaveTextContent('clusters unavailable');
    await user.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByRole('heading', { name: 'No clusters found' })).toBeInTheDocument();
  });
});
