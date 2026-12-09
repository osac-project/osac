import { Route, Routes, useLocation } from 'react-router-dom';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it } from 'vitest';

import {
  AddOnOperator,
  AddOnOperatorSchema,
  AddOnOperators,
  BareMetalInstanceCatalogItem,
  BareMetalInstanceCatalogItems,
  BareMetalInstanceTypes,
  Capabilities,
  ClusterCatalogItem,
  ClusterCatalogItemSchema,
  ClusterCatalogItems,
  ClusterTemplateReferenceSchema,
  ClusterVersions,
  ComputeInstanceCatalogItem,
  ComputeInstanceCatalogItemSchema,
  ComputeInstanceCatalogItems,
  ComputeInstanceTemplateReferenceSchema,
  DiskImages,
  InstanceTypes,
  Metadata,
  MetadataSchema,
  SelfSubjectAccessReviews,
  ServiceTier,
} from '@osac/types';
import { CATALOG_ITEMS_VIEW_KEY } from '@osac/ui-components/components/catalog/catalogItemDisplay';
import { getViewTypePrefKey } from '@osac/ui-components/hooks/use-view-type';

import CatalogPage from './CatalogPage';
import BareMetalInstanceCatalogItemDetailPage from '../../components/BareMetalInstanceCatalogItem/Details/BareMetalInstanceCatalogItemDetailPage';
import ClusterCatalogItemDetailPage from '../../components/ClusterCatalogItem/Details/ClusterCatalogItemDetailPage';
import VMCatalogItemDetailPage from '../../components/VMCatalogItem/Details/VMCatalogItemDetailPage';
import type { UserRole } from '../../shellTypes';
import {
  type CatalogListFilterableItem,
  catalogItemMatchesListFilter,
} from '../../test-utils/catalog-item-list-filter';
import { wrapWithAuthInterceptor } from '../../test-utils/createMockConnectTransport';
import { renderWithProviders } from '../../test-utils/TestProviders';

const catalogItemsViewPrefKey = getViewTypePrefKey(CATALOG_ITEMS_VIEW_KEY);

const allCatalogServiceTiers = [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS];

const vmCatalogMetaData: Metadata = {
  $typeName: 'osac.public.v1.Metadata',
  name: 'catalog-rhel-9',
  annotations: {},
  creator: 'foo',
  labels: {},
  project: 'foo',
  tenant: 'foo',
  version: 1,
};

const vmCatalogItem: ComputeInstanceCatalogItem = {
  $typeName: 'osac.public.v1.ComputeInstanceCatalogItem',
  id: 'catalog-rhel-9',
  metadata: vmCatalogMetaData,
  title: 'RHEL 9 catalog',
  description: 'RHEL 9 base image',
  template: create(ComputeInstanceTemplateReferenceSchema, { id: 'tpl-rhel-9' }),
  published: true,
  templateParameters: {},
};

const vmCatalogItemWithReferences = create(ComputeInstanceCatalogItemSchema, {
  id: vmCatalogItem.id,
  metadata: vmCatalogMetaData,
  title: vmCatalogItem.title,
  template: { id: 'tpl-rhel-9' },
  published: true,
  templateParameters: {},
  fields: {
    instanceType: {
      behavior: {
        case: 'locked',
        value: { id: 'instance-type-id', name: '  General purpose  ' },
      },
    },
    diskImage: {
      behavior: {
        case: 'editable',
        value: { defaultValue: { id: 'disk-image-id', name: '  RHEL 10  ' } },
      },
    },
  },
});

const vmCatalogItemWithIdOnlyReferences = create(ComputeInstanceCatalogItemSchema, {
  id: 'catalog-rhel-8',
  metadata: { ...vmCatalogMetaData, name: 'catalog-rhel-8' },
  title: 'RHEL 8 catalog',
  template: { id: 'tpl-rhel-8' },
  published: true,
  templateParameters: {},
  fields: {
    instanceType: {
      behavior: { case: 'locked', value: { id: 'instance-type-id-only' } },
    },
    diskImage: {
      behavior: {
        case: 'editable',
        value: { defaultValue: { id: 'disk-image-id-only' } },
      },
    },
  },
});

const clusterCatalogItem: ClusterCatalogItem = {
  $typeName: 'osac.public.v1.ClusterCatalogItem',
  id: 'catalog-openshift-4',
  metadata: {
    $typeName: 'osac.public.v1.Metadata',
    name: 'catalog-openshift-4',
    creator: 'admin',
    annotations: {},
    labels: {},
    project: 'foo',
    tenant: 'foo',
    version: 1,
  },
  title: 'OpenShift 4 cluster',
  description: 'Standard OpenShift cluster offering',
  template: create(ClusterTemplateReferenceSchema, { id: 'tpl-openshift-4' }),
  published: true,
  templateParameters: {},
};

const bareMetalCatalogItem: BareMetalInstanceCatalogItem = {
  $typeName: 'osac.public.v1.BareMetalInstanceCatalogItem',
  id: 'catalog-bare-metal-1',
  metadata: {
    $typeName: 'osac.public.v1.Metadata',
    name: 'catalog-bare-metal-1',
    creator: 'admin',
    annotations: {},
    labels: {},
    project: 'foo',
    tenant: 'foo',
    version: 1,
  },
  title: 'Bare metal offering',
  description: 'Standard bare metal offering',
  published: true,
  templateParameters: {},
};

const delay = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

type CatalogTransportOptions = {
  operatorItems?: AddOnOperator[];
  allowClusterUpdate?: boolean;
  enabledServices?: ServiceTier[];
  capabilitiesError?: Error;
  capabilitiesDelayMs?: number;
  vmItems?: ComputeInstanceCatalogItem[];
  clusterItems?: ClusterCatalogItem[];
  bmItems?: BareMetalInstanceCatalogItem[];
  vmError?: Error;
  clusterError?: Error;
  bmError?: Error;
  vmDelayMs?: number;
  clusterDelayMs?: number;
  bmDelayMs?: number;
  requestCounts?: CatalogRequestCounts;
};

type CatalogRequestCounts = {
  capabilities: number;
  vm: number;
  cluster: number;
  bm: number;
  resourceLookups: number;
};

const toConnectError = (error: Error) => {
  if (error.name === 'UnauthorizedError') {
    return new ConnectError('Unauthenticated', Code.Unauthenticated);
  }
  return new ConnectError(error.message, Code.Internal);
};

const toCatalogListResponse = <T extends CatalogListFilterableItem>(
  allItems: T[],
  req: { filter?: string; limit?: number },
) => {
  const filteredItems = allItems.filter((item) => catalogItemMatchesListFilter(item, req.filter));
  const items = req.limit === 0 ? [] : filteredItems;

  return {
    items,
    size: items.length,
    total: filteredItems.length,
  };
};

const catalogResourceTypeTabs = () => screen.getByRole('region', { name: 'catalog resource type' });

type CatalogTabServiceTier = ServiceTier.BMAAS | ServiceTier.CAAS | ServiceTier.VMAAS;

const catalogTypeTabName: Record<CatalogTabServiceTier, RegExp> = {
  [ServiceTier.BMAAS]: /Bare Metal Machines/,
  [ServiceTier.CAAS]: /Clusters/,
  [ServiceTier.VMAAS]: /Virtual Machines/,
};

const catalogTypeTab = (name: RegExp) => screen.getByRole('tab', { name });

const catalogListPathForKind = (kind: string) =>
  kind === 'bm' ? '/catalog/bare-metal' : kind === 'cluster' ? '/catalog/clusters' : '/catalog/vms';

const createCatalogPageTransport = ({
  operatorItems = [],
  allowClusterUpdate = true,
  enabledServices = [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS],
  capabilitiesError,
  capabilitiesDelayMs = 0,
  vmItems = [vmCatalogItem],
  clusterItems = [clusterCatalogItem],
  bmItems = [],
  vmError,
  clusterError,
  bmError,
  vmDelayMs = 0,
  clusterDelayMs = 0,
  bmDelayMs = 0,
  requestCounts,
}: CatalogTransportOptions = {}) =>
  wrapWithAuthInterceptor(
    createRouterTransport((router) => {
      router.service(Capabilities, {
        get: async () => {
          if (requestCounts) {
            requestCounts.capabilities += 1;
          }
          if (capabilitiesDelayMs) {
            await delay(capabilitiesDelayMs);
          }
          if (capabilitiesError) {
            throw toConnectError(capabilitiesError);
          }
          return { enabledServices };
        },
      });

      router.service(SelfSubjectAccessReviews, {
        create: (req) => ({
          object: {
            status: {
              allowed:
                allowClusterUpdate ||
                req.object?.spec?.service !== ClusterCatalogItems.typeName ||
                req.object?.spec?.method !== ClusterCatalogItems.method.update.name,
            },
          },
        }),
      });

      router.service(AddOnOperators, {
        list: (req) => {
          const items = operatorItems.slice(
            req.offset ?? 0,
            (req.offset ?? 0) + (req.limit ?? operatorItems.length),
          );
          return { items, size: items.length, total: operatorItems.length };
        },
        get: (req) => ({ object: operatorItems.find((item) => item.id === req.id) }),
      });

      router.service(ComputeInstanceCatalogItems, {
        list: async (req) => {
          if (requestCounts) {
            requestCounts.vm += 1;
          }
          if (vmDelayMs) {
            await delay(vmDelayMs);
          }
          if (vmError) {
            throw toConnectError(vmError);
          }
          return toCatalogListResponse(vmItems, req);
        },
        get: (req) => ({
          object: vmItems.find((i) => i.id === req.id),
        }),
      });

      router.service(ClusterCatalogItems, {
        list: async (req) => {
          if (requestCounts) {
            requestCounts.cluster += 1;
          }
          if (clusterDelayMs) {
            await delay(clusterDelayMs);
          }
          if (clusterError) {
            throw toConnectError(clusterError);
          }
          return toCatalogListResponse(clusterItems, req);
        },
        get: (req) => ({
          object: clusterItems.find((i) => i.id === req.id),
        }),
      });

      router.service(BareMetalInstanceCatalogItems, {
        list: async (req) => {
          if (requestCounts) {
            requestCounts.bm += 1;
          }
          if (bmDelayMs) {
            await delay(bmDelayMs);
          }
          if (bmError) {
            throw toConnectError(bmError);
          }
          return toCatalogListResponse(bmItems, req);
        },
        get: (req) => ({
          object: bmItems.find((i) => i.id === req.id),
        }),
      });

      router.service(InstanceTypes, {
        list: () => {
          if (requestCounts) {
            requestCounts.resourceLookups += 1;
          }
          return { items: [] };
        },
      });

      router.service(DiskImages, {
        list: () => {
          if (requestCounts) {
            requestCounts.resourceLookups += 1;
          }
          return { items: [] };
        },
      });

      router.service(BareMetalInstanceTypes, {
        list: () => {
          if (requestCounts) {
            requestCounts.resourceLookups += 1;
          }
          return { items: [] };
        },
      });

      router.service(ClusterVersions, {
        list: () => {
          if (requestCounts) {
            requestCounts.resourceLookups += 1;
          }
          return { items: [] };
        },
      });
    }),
  );

const unauthorizedTransport = createCatalogPageTransport({
  vmError: Object.assign(new Error(), { name: 'UnauthorizedError' }),
  clusterError: Object.assign(new Error(), { name: 'UnauthorizedError' }),
  bmError: Object.assign(new Error(), { name: 'UnauthorizedError' }),
});

const createRequestCounts = (): CatalogRequestCounts => ({
  capabilities: 0,
  vm: 0,
  cluster: 0,
  bm: 0,
  resourceLookups: 0,
});

const renderCatalogPage = (
  transport = unauthorizedTransport,
  enabledServices: ServiceTier[] = allCatalogServiceTiers,
  routerEntries = ['/catalog'],
  role: UserRole = 'admin',
) =>
  renderWithProviders(
    <Routes>
      <Route path="/catalog" element={<CatalogPage />} />
      <Route path="/catalog/vms" element={<CatalogPage routeKind="vm" />} />
      <Route path="/catalog/clusters" element={<CatalogPage routeKind="cluster" />} />
      <Route path="/catalog/bare-metal" element={<CatalogPage routeKind="bm" />} />
    </Routes>,
    {
      transport,
      routerEntries,
      apiFixtures: { enabledServices },
      session: { role },
    },
  );

const renderCatalogPageWithDetailRoutes = (
  transport = createCatalogPageTransport(),
  routerEntries = ['/catalog'],
  role: UserRole = 'admin',
) =>
  renderWithProviders(
    <Routes>
      <Route path="/catalog" element={<CatalogPage />} />
      <Route path="/catalog/vms" element={<CatalogPage routeKind="vm" />} />
      <Route path="/catalog/clusters" element={<CatalogPage routeKind="cluster" />} />
      <Route path="/catalog/vms/:id" element={<VMCatalogItemDetailPage />} />
      <Route path="/catalog/clusters/:id" element={<ClusterCatalogItemDetailPage />} />
      <Route path="/catalog/bare-metal/:id" element={<BareMetalInstanceCatalogItemDetailPage />} />
      <Route path="/catalog/clusters/:id/launch" element={<div>Create cluster page</div>} />
      <Route path="/catalog/vms/:id/launch" element={<div>Create virtual machine page</div>} />
    </Routes>,
    {
      transport,
      routerEntries,
      apiFixtures: { enabledServices: allCatalogServiceTiers },
      session: { role },
    },
  );

const renderCatalogPageWithCreateRoute = (
  transport = createCatalogPageTransport(),
  routerEntries = ['/catalog'],
  role: UserRole = 'admin',
  enabledServices: ServiceTier[] = allCatalogServiceTiers,
) =>
  renderWithProviders(
    <Routes>
      <Route path="/catalog" element={<CatalogPage />} />
      <Route path="/catalog/vms" element={<CatalogPage routeKind="vm" />} />
      <Route path="/catalog/clusters" element={<CatalogPage routeKind="cluster" />} />
      <Route path="/catalog/bare-metal" element={<CatalogPage routeKind="bm" />} />
      <Route path="/catalog/:kind/create" element={<div>Create catalog item page</div>} />
    </Routes>,
    { transport, routerEntries, apiFixtures: { enabledServices }, session: { role } },
  );

describe('CatalogPage', () => {
  beforeEach(() => {
    localStorage.clear();
  });

  it('previews included operators and policy in the cluster list table', async () => {
    localStorage.setItem(catalogItemsViewPrefKey, 'list');
    const configured = {
      ...clusterCatalogItem,
      fields: create(ClusterCatalogItemSchema, {
        fields: {
          addOnOperators: {
            behavior: {
              case: 'locked',
              value: { items: [{ id: 'gpu', name: 'gpu-stored' }] },
            },
          },
        },
      }).fields,
    };
    const empty = create(ClusterCatalogItemSchema, {
      id: 'empty',
      metadata: { name: 'empty', tenant: 'foo' },
      published: true,
    });
    renderCatalogPage(
      createCatalogPageTransport({
        clusterItems: [configured, empty],
        operatorItems: [create(AddOnOperatorSchema, { id: 'gpu', title: 'GPU operator' })],
      }),
      allCatalogServiceTiers,
      ['/catalog/clusters'],
      'tenant-user',
    );

    const table = await screen.findByRole('grid', { name: 'Catalog items' });
    expect(await within(table).findByText('gpu-stored')).toBeInTheDocument();
    const rows = within(table).getAllByRole('row');
    expect(rows[1]).toHaveTextContent('Locked');
    expect(rows[2]).toHaveTextContent('No operators configured');
    expect(rows[2]).toHaveTextContent('Editable');
  });

  it('does not offer cluster Edit from the list when method permission is denied', async () => {
    const { user } = renderCatalogPage(
      createCatalogPageTransport({ allowClusterUpdate: false }),
      allCatalogServiceTiers,
      ['/catalog/clusters'],
      'admin',
    );
    await screen.findByRole('link', { name: 'catalog-openshift-4' });
    await user.click(screen.getByRole('button', { name: 'Actions for catalog-openshift-4' }));
    expect(screen.queryByRole('menuitem', { name: 'Edit' })).not.toBeInTheDocument();
  });

  it('keeps type filter toggles in the DOM when catalog queries return 401', async () => {
    renderCatalogPage();

    await waitFor(() => {
      expect(screen.getByText('Unauthorized')).toBeInTheDocument();
    });

    expect(catalogResourceTypeTabs()).toBeInTheDocument();
    expect(
      screen.getByRole('button', { name: 'Filter catalog by publication status' }),
    ).toBeInTheDocument();
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.VMAAS])).toBeInTheDocument();
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Filter catalog by keyword' })).toBeInTheDocument();
  });

  it('lets users change the selected type filter after a 401', async () => {
    const PathProbe = () => {
      const { pathname } = useLocation();
      return <div data-testid="catalog-path">{pathname}</div>;
    };
    const { user } = renderWithProviders(
      <Routes>
        <Route
          path="/catalog"
          element={
            <>
              <CatalogPage />
              <PathProbe />
            </>
          }
        />
        <Route
          path="/catalog/clusters"
          element={
            <>
              <CatalogPage routeKind="cluster" />
              <PathProbe />
            </>
          }
        />
      </Routes>,
      {
        transport: unauthorizedTransport,
        routerEntries: ['/catalog'],
        apiFixtures: { enabledServices: allCatalogServiceTiers },
        session: { role: 'admin' },
      },
    );

    await waitFor(() => {
      expect(screen.getByText('Unauthorized')).toBeInTheDocument();
    });

    await user.click(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS]));

    await waitFor(() => {
      expect(screen.getByTestId('catalog-path')).toHaveTextContent('/catalog/clusters');
      expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).toHaveAttribute(
        'aria-selected',
        'true',
      );
    });
    expect(screen.getByText('Unauthorized')).toBeInTheDocument();
  });

  it('shows loading indicators on catalog tabs while totals are loading', async () => {
    renderCatalogPage(
      createCatalogPageTransport({ vmDelayMs: 250, clusterItems: [] }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
    );

    expect(within(catalogResourceTypeTabs()).getAllByRole('progressbar').length).toBeGreaterThan(0);
    const searchInput = await screen.findByRole('textbox', { name: 'Filter catalog by keyword' });
    expect(searchInput).toBeEnabled();

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(searchInput).toBeEnabled();
  });

  it('selects Bare Metal by default (first in priority order) and shows only its items', async () => {
    renderCatalogPage(createCatalogPageTransport({ bmItems: [bareMetalCatalogItem] }));

    await waitFor(() => {
      expect(screen.getByText(bareMetalCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(vmCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
    expect(screen.queryByText(clusterCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.BMAAS])).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it('falls back to the next enabled tier in priority order when Bare Metal is disabled', async () => {
    renderCatalogPage(createCatalogPageTransport(), [ServiceTier.CAAS, ServiceTier.VMAAS]);

    await waitFor(() => {
      expect(screen.getByText(clusterCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(vmCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).toHaveAttribute(
      'aria-selected',
      'true',
    );
  });

  it.each([
    {
      service: ServiceTier.CAAS,
      title: clusterCatalogItem.metadata?.name ?? '',
      enabledRequest: 'cluster',
      disabledRequests: ['vm', 'bm'],
      disabledFilters: [ServiceTier.VMAAS, ServiceTier.BMAAS] as const,
    },
    {
      service: ServiceTier.VMAAS,
      title: vmCatalogItem.metadata?.name ?? '',
      enabledRequest: 'vm',
      disabledRequests: ['cluster', 'bm'],
      disabledFilters: [ServiceTier.CAAS, ServiceTier.BMAAS] as const,
    },
    {
      service: ServiceTier.BMAAS,
      title: bareMetalCatalogItem.metadata?.name ?? '',
      enabledRequest: 'bm',
      disabledRequests: ['vm', 'cluster'],
      disabledFilters: [ServiceTier.VMAAS, ServiceTier.CAAS] as const,
    },
  ] as const satisfies ReadonlyArray<{
    service: CatalogTabServiceTier;
    title: string;
    enabledRequest: string;
    disabledRequests: readonly string[];
    disabledFilters: readonly CatalogTabServiceTier[];
  }>)(
    'renders only the $service service surface and queries its catalog',
    async ({ service, title, enabledRequest, disabledRequests, disabledFilters }) => {
      const requestCounts = createRequestCounts();
      renderCatalogPage(
        createCatalogPageTransport({
          bmItems: [bareMetalCatalogItem],
          requestCounts,
        }),
        [service],
      );

      await waitFor(() => {
        expect(screen.getByText(title)).toBeInTheDocument();
      });

      expect(requestCounts.capabilities).toBe(0);
      expect(requestCounts[enabledRequest as keyof CatalogRequestCounts]).toBeGreaterThanOrEqual(1);
      for (const request of disabledRequests) {
        expect(requestCounts[request as keyof CatalogRequestCounts]).toBe(0);
      }
      for (const filter of disabledFilters) {
        expect(
          screen.queryByRole('tab', { name: catalogTypeTabName[filter] }),
        ).not.toBeInTheDocument();
      }
    },
  );

  it('loads without service catalog requests when enabled services are MASS', async () => {
    const requestCounts = createRequestCounts();
    renderCatalogPage(createCatalogPageTransport({ requestCounts }), [ServiceTier.MAAS]);

    expect(
      await screen.findByRole('heading', { name: 'No catalog items found' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Create catalog items from master templates, then attach them to tenants.'),
    ).toBeInTheDocument();
    expect(requestCounts).toEqual({
      capabilities: 0,
      vm: 0,
      cluster: 0,
      bm: 0,
      resourceLookups: 0,
    });
    expect(screen.queryByRole('region', { name: 'catalog resource type' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.VMAAS] }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.CAAS] }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.BMAAS] }),
    ).not.toBeInTheDocument();
  });

  it('loads without service catalog requests when enabled services are empty', async () => {
    const requestCounts = createRequestCounts();
    renderCatalogPage(createCatalogPageTransport({ requestCounts }), []);

    expect(
      await screen.findByRole('heading', { name: 'No catalog items found' }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Create catalog items from master templates, then attach them to tenants.'),
    ).toBeInTheDocument();
    expect(screen.getByText('No catalog services are enabled.')).toBeInTheDocument();
    expect(requestCounts).toEqual({
      capabilities: 0,
      vm: 0,
      cluster: 0,
      bm: 0,
      resourceLookups: 0,
    });
    expect(screen.queryByRole('region', { name: 'catalog resource type' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.VMAAS] }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.CAAS] }),
    ).not.toBeInTheDocument();
    expect(
      screen.queryByRole('tab', { name: catalogTypeTabName[ServiceTier.BMAAS] }),
    ).not.toBeInTheDocument();
  });

  it('shows only the selected type when a different type is chosen', async () => {
    const { user } = renderCatalogPage(createCatalogPageTransport(), allCatalogServiceTiers, [
      '/catalog/vms',
    ]);

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(clusterCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();

    await user.click(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS]));

    await waitFor(() => {
      expect(screen.getByText(clusterCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(vmCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
  });

  it('filters catalog items by publication status', async () => {
    const unpublishedVmItem: ComputeInstanceCatalogItem = {
      ...vmCatalogItem,
      id: 'catalog-rhel-8-draft',
      metadata: {
        ...vmCatalogMetaData,
        name: 'catalog-rhel-8-draft',
      },
      title: 'RHEL 8 draft',
      published: false,
    };

    const { user } = renderCatalogPage(
      createCatalogPageTransport({
        vmItems: [vmCatalogItem, unpublishedVmItem],
        clusterItems: [],
      }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
    );

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
      expect(screen.getByText(unpublishedVmItem.metadata?.name ?? '')).toBeInTheDocument();
    });

    expect(document.getElementById(`catalog-item-card-${unpublishedVmItem.id}`)).toHaveClass(
      'pf-m-secondary',
    );

    await user.click(screen.getByRole('button', { name: 'Filter catalog by publication status' }));
    await user.click(screen.getByRole('option', { name: 'Unpublished' }));

    await waitFor(() => {
      expect(screen.getByText(unpublishedVmItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(vmCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Filter catalog by publication status' }));
    await user.click(screen.getByRole('option', { name: 'Published' }));

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(unpublishedVmItem.metadata?.name ?? '')).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Filter catalog by publication status' }));
    await user.click(screen.getByRole('option', { name: 'All publish states' }));

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
      expect(screen.getByText(unpublishedVmItem.metadata?.name ?? '')).toBeInTheDocument();
    });
  });

  it('hides unpublished catalog items from tenant users', async () => {
    localStorage.setItem(catalogItemsViewPrefKey, 'list');

    const unpublishedVmItem: ComputeInstanceCatalogItem = {
      ...vmCatalogItem,
      id: 'catalog-rhel-9-draft',
      metadata: {
        ...vmCatalogMetaData,
        name: 'catalog-rhel-9-draft',
      },
      title: 'RHEL 9 draft',
      published: false,
    };

    renderCatalogPage(
      createCatalogPageTransport({
        vmItems: [vmCatalogItem, unpublishedVmItem],
        clusterItems: [],
      }),
      [ServiceTier.VMAAS],
      ['/catalog/vms'],
      'tenant-user',
    );

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(unpublishedVmItem.metadata?.name ?? '')).not.toBeInTheDocument();
  });

  it('keeps the selected catalog visible when an unrelated catalog query fails', async () => {
    renderCatalogPage(
      createCatalogPageTransport({
        clusterError: Object.assign(new Error(), { name: 'UnauthorizedError' }),
      }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
    );

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    // The selected VM query succeeds, and the unrelated cluster query failure
    // must not replace the selected catalog with an error state.
    expect(screen.queryByText('Unauthorized')).not.toBeInTheDocument();
    expect(screen.queryByText(clusterCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.VMAAS])).toHaveTextContent('1');
    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).not.toHaveTextContent('1');
  });

  it('loads enabled catalog tabs', async () => {
    const requestCounts = createRequestCounts();
    renderCatalogPage(
      createCatalogPageTransport({
        requestCounts,
      }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
    );

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });

    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.VMAAS])).toHaveTextContent('1');
    expect(requestCounts.vm).toBe(2);
    expect(requestCounts.cluster).toBe(1);
    expect(requestCounts.bm).toBe(1);
  });

  it('shows a generic section error for non-401 failures', async () => {
    renderCatalogPage(
      createCatalogPageTransport({ clusterError: new Error('Catalog service unavailable') }),
      allCatalogServiceTiers,
      ['/catalog/clusters'],
    );

    await waitFor(() => {
      expect(screen.getByText('Catalog service unavailable')).toBeInTheDocument();
    });

    expect(screen.queryByText('Unauthorized')).not.toBeInTheDocument();
    expect(screen.getByRole('textbox', { name: 'Filter catalog by keyword' })).toBeEnabled();
  });

  it('shows an empty state when no catalog items are returned', async () => {
    renderCatalogPage(createCatalogPageTransport({ vmItems: [], clusterItems: [], bmItems: [] }));

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No catalog items found', level: 2 }),
      ).toBeInTheDocument();
    });

    expect(screen.getByText('No catalog items are available yet.')).toBeInTheDocument();
  });

  it('filters catalog items by the search keyword', async () => {
    const secondVmItem: ComputeInstanceCatalogItem = {
      ...vmCatalogItem,
      id: 'catalog-fedora-40',
      metadata: {
        $typeName: 'osac.public.v1.Metadata',
        name: 'catalog-fedora-40',
        annotations: {},
        creator: 'foo',
        labels: {},
        project: 'foo',
        tenant: 'foo',
        version: 1,
      },
      title: 'Fedora 40 catalog',
    };

    renderWithProviders(
      <Routes>
        <Route path="/catalog/vms" element={<CatalogPage routeKind="vm" />} />
      </Routes>,
      {
        transport: createCatalogPageTransport({
          vmItems: [vmCatalogItem, secondVmItem],
          clusterItems: [],
        }),
        routerEntries: ['/catalog/vms?search=fedora'],
      },
    );

    await waitFor(() => {
      expect(screen.getByText(secondVmItem.metadata?.name ?? '')).toBeInTheDocument();
    });
    expect(screen.queryByText(vmCatalogItem.metadata?.name ?? '')).not.toBeInTheDocument();
  });

  it('shows a search-specific empty state when the filter matches nothing', async () => {
    renderWithProviders(
      <Routes>
        <Route path="/catalog/vms" element={<CatalogPage routeKind="vm" />} />
      </Routes>,
      {
        transport: createCatalogPageTransport({ clusterItems: [] }),
        routerEntries: ['/catalog/vms?search=no-such-catalog-item'],
      },
    );

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No catalog items match your filters', level: 2 }),
      ).toBeInTheDocument();
    });
    expect(
      screen.getByText('Try a different service, publish status, tenant, or search term.'),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Clear all filters' })).toBeInTheDocument();
  });

  it('clears publish and search filters without dropping unrelated params or the selected kind', async () => {
    const LocationSearchProbe = () => {
      const { search } = useLocation();
      return <div data-testid="location-search">{search}</div>;
    };
    localStorage.setItem(catalogItemsViewPrefKey, 'list');

    const { user } = renderWithProviders(
      <Routes>
        <Route
          path="/catalog/clusters"
          element={
            <>
              <CatalogPage routeKind="cluster" />
              <LocationSearchProbe />
            </>
          }
        />
      </Routes>,
      {
        transport: createCatalogPageTransport({ bmItems: [bareMetalCatalogItem] }),
        routerEntries: ['/catalog/clusters?published=unpublished&search=no-such-item&keep=1'],
      },
    );

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: 'No catalog items match your filters', level: 2 }),
      ).toBeInTheDocument();
    });

    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).toHaveAttribute(
      'aria-selected',
      'true',
    );
    expect(
      screen.getByRole('button', { name: 'Filter catalog by publication status' }),
    ).toHaveTextContent('Unpublished');
    expect(screen.getByRole('textbox', { name: 'Filter catalog by keyword' })).toHaveValue(
      'no-such-item',
    );

    await user.click(screen.getByRole('button', { name: 'Clear all filters' }));

    // Clearing the filters keeps the route-selected kind; only the publish and
    // search filters are reset.
    await waitFor(() => {
      expect(screen.getByText(clusterCatalogItem.metadata?.name || 'N/A')).toBeInTheDocument();
    });

    expect(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS])).toHaveAttribute(
      'aria-selected',
      'true',
    );
    expect(
      screen.getByRole('button', { name: 'Filter catalog by publication status' }),
    ).toHaveTextContent('All publish states');
    expect(screen.getByRole('textbox', { name: 'Filter catalog by keyword' })).toHaveValue('');
    // Only the filter params are removed; unrelated params must survive.
    expect(screen.getByTestId('location-search')).toHaveTextContent('?keep=1');
    // View preference is stored separately from URL filters, so list view must survive the clear.
    expect(screen.getByRole('grid', { name: 'Catalog items' })).toBeInTheDocument();
  });

  it('navigates to cluster create from the catalog item detail page', async () => {
    const { user } = renderCatalogPageWithDetailRoutes(
      createCatalogPageTransport(),
      ['/catalog/clusters'],
      'tenant-admin',
    );

    await waitFor(() => {
      expect(screen.getByText(clusterCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });

    await user.click(screen.getByRole('link', { name: clusterCatalogItem.metadata?.name ?? '' }));

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: clusterCatalogItem.metadata?.name, level: 1 }),
      ).toBeInTheDocument();
    });
    await user.click(await screen.findByRole('button', { name: 'Launch instance' }));

    await waitFor(() => {
      expect(screen.getByText('Create cluster page')).toBeInTheDocument();
    });
  });

  it('navigates to VM create from the catalog item detail page', async () => {
    const { user } = renderCatalogPageWithDetailRoutes(
      createCatalogPageTransport(),
      ['/catalog/vms'],
      'tenant-admin',
    );

    await waitFor(() => {
      expect(screen.getByText(vmCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
    });

    await user.click(screen.getByRole('link', { name: vmCatalogItem.metadata?.name ?? '' }));

    await waitFor(() => {
      expect(
        screen.getByRole('heading', { name: vmCatalogItem.metadata?.name, level: 1 }),
      ).toBeInTheDocument();
    });

    await user.click(await screen.findByRole('button', { name: 'Launch instance' }));

    await waitFor(() => {
      expect(screen.getByText('Create virtual machine page')).toBeInTheDocument();
    });
  });

  it('switches to a list table that links to catalog item details', async () => {
    const requestCounts = createRequestCounts();
    localStorage.setItem(catalogItemsViewPrefKey, 'list');
    const { user } = renderCatalogPage(
      createCatalogPageTransport({
        vmItems: [vmCatalogItemWithReferences, vmCatalogItemWithIdOnlyReferences],
        requestCounts,
      }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
    );

    await waitFor(() => {
      expect(
        screen.getByText(vmCatalogItemWithReferences.metadata?.name ?? ''),
      ).toBeInTheDocument();
    });

    const table = await screen.findByRole('grid', { name: 'Catalog items' });
    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Name', 'Status', 'Instance type', 'Disk image', 'Visibility', 'Created', '']);
    expect(
      within(table).queryByRole('columnheader', { name: 'Configuration' }),
    ).not.toBeInTheDocument();
    expect(within(table).getByRole('columnheader', { name: 'Visibility' })).toBeInTheDocument();
    expect(within(table).getByRole('columnheader', { name: 'Created' })).toBeInTheDocument();

    const row = within(table).getAllByRole('row')[1];
    const cells = within(row).getAllByRole('cell');
    expect(cells[2].textContent).toBe('  General purpose  ');
    expect(cells[3].textContent).toBe('  RHEL 10  ');
    expect(row).not.toHaveTextContent('instance-type-id');
    expect(row).not.toHaveTextContent('disk-image-id');

    const idOnlyRow = within(table).getAllByRole('row')[2];
    const idOnlyCells = within(idOnlyRow).getAllByRole('cell');
    expect(idOnlyCells[2].textContent).toBe('-');
    expect(idOnlyCells[3].textContent).toBe('-');
    expect(idOnlyRow).not.toHaveTextContent('instance-type-id-only');
    expect(idOnlyRow).not.toHaveTextContent('disk-image-id-only');
    expect(requestCounts.resourceLookups).toBe(0);

    expect(
      screen.getByRole('link', { name: vmCatalogItemWithReferences.metadata?.name }),
    ).toHaveAttribute('href', `/catalog/vms/${vmCatalogItemWithReferences.id}`);

    await user.click(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS]));

    await waitFor(() => {
      expect(screen.getByRole('link', { name: clusterCatalogItem.metadata?.name })).toHaveAttribute(
        'href',
        `/catalog/clusters/${clusterCatalogItem.id}`,
      );
    });
  });

  it('shows visibility before the added date for tenant admins', async () => {
    localStorage.setItem(catalogItemsViewPrefKey, 'list');

    const catalogItem = {
      ...vmCatalogItem,
      metadata: create(MetadataSchema, {
        name: vmCatalogItem.metadata?.name,
        creator: 'creator-user-id',
        tenant: 'shared',
      }),
    };

    renderCatalogPage(
      createCatalogPageTransport({ vmItems: [catalogItem], clusterItems: [] }),
      allCatalogServiceTiers,
      ['/catalog/vms'],
      'tenant-admin',
    );

    const table = await screen.findByRole('grid', { name: 'Catalog items' });

    expect(
      within(table)
        .getAllByRole('columnheader')
        .map((header) => header.textContent),
    ).toEqual(['Name', 'Status', 'Instance type', 'Disk image', 'Visibility', 'Created', '']);
    expect(within(table).getByRole('columnheader', { name: 'Visibility' })).toBeInTheDocument();
    expect(within(table).getByRole('columnheader', { name: 'Created' })).toBeInTheDocument();
    expect(within(table).getByText('Global public')).toBeInTheDocument();
  });

  describe('Create catalog item action', () => {
    const openCreateCatalogDropdown = async (user: {
      click: (element: Element) => Promise<void>;
    }) => {
      await user.click(await screen.findByRole('button', { name: 'Create catalog item' }));
    };

    it.each([
      { kind: 'bm', item: bareMetalCatalogItem, label: 'Create bare metal catalog item' },
      { kind: 'cluster', item: clusterCatalogItem, label: 'Create cluster catalog item' },
      { kind: 'vm', item: vmCatalogItem, label: 'Create VM catalog item' },
    ] as const)('maps $kind to its create service and label', async ({ kind, item, label }) => {
      const { user } = renderCatalogPageWithCreateRoute(
        createCatalogPageTransport({
          vmItems: [vmCatalogItem],
          clusterItems: [clusterCatalogItem],
          bmItems: [bareMetalCatalogItem],
        }),
        [catalogListPathForKind(kind)],
      );

      await waitFor(() => {
        expect(screen.getByText(item.metadata?.name ?? '')).toBeInTheDocument();
      });

      await openCreateCatalogDropdown(user);
      const createLink = screen.getByRole('menuitem', { name: label });
      await waitFor(() => expect(createLink).not.toHaveAttribute('aria-disabled', 'true'));
      expect(createLink).toHaveAttribute('href', `/catalog/${kind}/create`);

      await user.click(createLink);

      expect(screen.getByText('Create catalog item page')).toBeInTheDocument();
    });

    it('lists every enabled create action regardless of the selected type tab', async () => {
      const { user } = renderCatalogPageWithCreateRoute(
        createCatalogPageTransport({
          vmItems: [vmCatalogItem],
          clusterItems: [clusterCatalogItem],
          bmItems: [bareMetalCatalogItem],
        }),
        ['/catalog/vms'],
      );

      await screen.findByText(vmCatalogItem.metadata?.name ?? '');
      await openCreateCatalogDropdown(user);

      expect(screen.getByRole('menuitem', { name: 'Create VM catalog item' })).toBeInTheDocument();
      expect(
        screen.getByRole('menuitem', { name: 'Create cluster catalog item' }),
      ).toBeInTheDocument();
      expect(
        screen.getByRole('menuitem', { name: 'Create bare metal catalog item' }),
      ).toBeInTheDocument();

      await user.click(catalogTypeTab(catalogTypeTabName[ServiceTier.CAAS]));

      await waitFor(() => {
        expect(screen.getByText(clusterCatalogItem.metadata?.name ?? '')).toBeInTheDocument();
      });

      await openCreateCatalogDropdown(user);
      expect(screen.getByRole('menuitem', { name: 'Create VM catalog item' })).toBeInTheDocument();
      expect(
        screen.getByRole('menuitem', { name: 'Create cluster catalog item' }),
      ).toBeInTheDocument();
      expect(
        screen.getByRole('menuitem', { name: 'Create bare metal catalog item' }),
      ).toBeInTheDocument();
    });

    it('is shown for tenant-admin', async () => {
      const { user } = renderCatalogPageWithCreateRoute(undefined, ['/catalog'], 'tenant-admin');

      await openCreateCatalogDropdown(user);
      expect(
        screen.getByRole('menuitem', { name: 'Create bare metal catalog item' }),
      ).toBeInTheDocument();
    });

    it('is hidden for tenant-user', async () => {
      renderCatalogPageWithCreateRoute(undefined, ['/catalog'], 'tenant-user');

      await waitFor(() => {
        expect(catalogResourceTypeTabs()).toBeInTheDocument();
      });
      expect(screen.queryByRole('button', { name: 'Create catalog item' })).not.toBeInTheDocument();
    });

    it('is hidden when no catalog services are enabled', async () => {
      renderCatalogPageWithCreateRoute(undefined, ['/catalog'], 'admin', []);

      expect(
        await screen.findByRole('heading', { name: 'No catalog items found' }),
      ).toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Create catalog item' })).not.toBeInTheDocument();
    });
  });
});
