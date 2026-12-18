import { test as base, expect } from '@playwright/test';
import { statSync } from 'node:fs';
import { resolve, sep } from 'node:path';
import { fileURLToPath } from 'node:url';

const shellOrigin = 'https://osac.test';
const assetsOrigin = 'https://ai-grid-assets.test';
const assetsPrefix = '/plugins/ai-grid-provider-console/';
const pluginId = 'ai-grid-provider-console';

const hostBuild = fileURLToPath(new URL('../../../app-frontend/dist/', import.meta.url));
const pluginBuild = fileURLToPath(
  new URL('../../../../plugins/ai-grid/frontend/node_modules/.osac-shell-test/', import.meta.url),
);

const assetFile = (root: string, path: string) => {
  const file = resolve(root, `.${path}`);
  if (!file.startsWith(root.endsWith(sep) ? root : root + sep)) {
    throw new Error(`Unexpected asset path ${path}`);
  }
  const entry = statSync(file, { throwIfNoEntry: false });
  if (!entry?.isFile()) {
    throw new Error(
      `Missing production asset ${file}. Build the OSAC shell and AI grid bundles before running.`,
    );
  }
  return file;
};

const model = (id: string) => ({
  id,
  metadata: { name: id, version: 1, annotations: { 'openshift.io/display-name': `Model ${id}` } },
  spec: { model: { uri: 'hf://fixture/model' }, replicas: 1 },
  status: { state: 'MODEL_STATE_READY', placement: { selectedClusters: ['site-a'] } },
});

const clusters = [
  {
    id: 'site-a',
    metadata: {
      name: 'site-a',
      labels: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference', location: 'site-a' },
    },
    status: { aiGridMember: true, location: { latitude: 32, longitude: -81 } },
  },
];

const organization = { id: 'org-research', metadata: { name: 'org-research' } };

const initialSubscription = {
  id: 'research',
  metadata: {
    name: 'research',
    version: 1,
    annotations: { 'openshift.io/display-name': 'Research access' },
  },
  spec: {
    organization: { id: 'org-research' },
    owner: { groups: ['researchers'] },
    modelRefs: [{ name: 'alpha', modelId: 'alpha', displayName: 'Model alpha', unlimited: true }],
    priority: 1,
  },
};

const dashboard = (id: string, title: string, text: string) => ({
  kind: 'Dashboard',
  metadata: { name: id, project: 'ai-grid' },
  spec: {
    display: { name: title },
    duration: '1h',
    refreshInterval: '0s',
    variables: [{ kind: 'TextVariable', spec: { name: 'cluster', value: 'site-b' } }],
    panels: {
      details: {
        kind: 'Panel',
        spec: { display: { name: title }, plugin: { kind: 'Markdown', spec: { text } } },
      },
    },
    layouts: [
      {
        kind: 'Grid',
        spec: {
          items: [{ x: 0, y: 0, width: 24, height: 6, content: { $ref: '#/spec/panels/details' } }],
        },
      },
    ],
  },
});

const dashboards = [
  dashboard(
    'dashboard-1-fleet-admin',
    'Fleet health',
    '[Open cluster usage](/projects/ai-grid/dashboards/dashboard-2-usage-admin?var-cluster=site-a&start=1790812800000&end=1790816400000)',
  ),
  dashboard('dashboard-2-usage-admin', 'Cluster usage', 'Usage for ${cluster}'),
];

interface GridFixture {
  mount: string;
  provider: string;
  requests: URL[];
  shell: boolean;
  useTenantSession: () => void;
  setAccess: (access: 'admin' | 'denied' | 'expired') => void;
}

export const test = base.extend<{ grid: GridFixture }>({
  grid: async ({ page }, provide, info) => {
    const shell = info.project.name === 'OSAC shell';
    const mount = shell ? '/extensions/ai-grid' : '';
    const provider = shell ? `/api/plugin/${pluginId}` : '';
    const root = shell ? hostBuild : resolve(pluginBuild, 'standalone');
    const requests: URL[] = [];
    const unexpected: string[] = [];
    let access: 'admin' | 'denied' | 'expired' = 'admin';
    let tenantSession = false;
    let subscription: typeof initialSubscription | undefined = structuredClone(initialSubscription);
    await page.route('**/*', async (route) => {
      const request = route.request();
      const url = new URL(request.url());
      const { origin, pathname } = url;
      requests.push(url);

      if (origin === assetsOrigin && pathname.startsWith(assetsPrefix) && shell) {
        const path = assetFile(
          resolve(pluginBuild, 'plugin'),
          pathname.slice(assetsPrefix.length - 1),
        );
        return route.fulfill({ path, headers: { 'access-control-allow-origin': shellOrigin } });
      }
      if (origin !== shellOrigin) {
        unexpected.push(request.url());
        return route.abort();
      }
      if (request.isNavigationRequest()) {
        return route.fulfill({ path: assetFile(root, '/index.html') });
      }
      if (/^\/(?:assets\/|locales\/|[^/]+\.(?:js|svg|ico)$)/.test(pathname)) {
        return route.fulfill({ path: assetFile(root, pathname) });
      }
      switch (pathname) {
        case '/api/plugins':
          return route.fulfill({ json: [{ id: pluginId, url: assetsOrigin + assetsPrefix }] });
        case '/api/login/info':
          return route.fulfill({
            json: {
              username: 'browser-fixture',
              roles: tenantSession ? [] : ['cloud-provider-admin'],
              groups: [],
              tenantId: tenantSession ? organization.id : '',
            },
          });
        case '/api/login/refresh':
          return route.fulfill({ json: { expiresIn: 3600 } });
        case '/api/fulfillment/osac.public.v1.Capabilities/Get':
          return route.fulfill({
            json: tenantSession ? { enabledServices: ['SERVICE_TIER_CAAS'] } : {},
          });
        case '/api/fulfillment/osac.public.v1.Clusters/List':
        case '/api/fulfillment/osac.public.v1.ClusterVersions/List':
        case '/api/fulfillment/osac.public.v1.Projects/List':
          return route.fulfill({ json: { items: [], size: 0, total: 0 } });
        case '/api/fulfillment/osac.public.v1.SelfSubjectAccessReviews/Create':
          return route.fulfill({ json: { object: { status: { allowed: false } } } });
        case '/api/fulfillment/osac.public.v1.Tenants/List':
        case '/api/fulfillment/osac.private.v1.Tenants/List':
          return route.fulfill({ json: { items: [] } });
        case `${provider}/api/v1/user`:
          return access === 'expired'
            ? route.fulfill({ status: 401, json: { error: { message: 'Session expired' } } })
            : route.fulfill({
                json: {
                  data: {
                    username: 'browser-fixture',
                    groups: [],
                    isProviderAdmin: access === 'admin',
                  },
                },
              });
        case `${provider}/api/v1/provider-config`:
        case `${provider}/api/v1/config`:
          return route.fulfill({
            json: {
              data: { mapTileUrl: '', monitoring: { enabled: true, persesProject: 'ai-grid' } },
            },
          });
        case `${provider}/ai_grid.v1.Models/List`:
          return route.fulfill({ json: { items: ['alpha', 'deploy', 'view', 'edit'].map(model) } });
        case `${provider}/ai_grid.v1.Models/Get`: {
          const input = JSON.parse(
            url.searchParams.get('message') ?? request.postData() ?? '{}',
          ) as { id?: string };
          return route.fulfill({ json: { object: model(input.id ?? '') } });
        }
        case `${provider}/ai_grid.v1.Clusters/List`:
          return route.fulfill({ json: { items: clusters } });
        case `${provider}/ai_grid.v1.Clusters/Get`:
          return route.fulfill({ json: { object: clusters[0] } });
        case `${provider}/ai_grid.v1.Subscriptions/List`:
          return route.fulfill({ json: { items: subscription ? [subscription] : [] } });
        case `${provider}/ai_grid.v1.Subscriptions/Get`:
          return subscription
            ? route.fulfill({ json: { object: subscription } })
            : route.fulfill({
                status: 404,
                json: { code: 'not_found', message: 'Subscription was deleted' },
              });
        case `${provider}/ai_grid.v1.Subscriptions/Update`: {
          const { object } = JSON.parse(request.postData() ?? '{}') as {
            object?: typeof initialSubscription;
          };
          if (!subscription || !object || object.id !== subscription.id) {
            throw new Error('Expected an update for the test subscription');
          }
          subscription = { ...object, metadata: { ...object.metadata, version: 2 } };
          return route.fulfill({ json: { object: subscription } });
        }
        case `${provider}/ai_grid.v1.Subscriptions/Delete`:
          subscription = undefined;
          return route.fulfill({ json: {} });
        case `${provider}/ai_grid.v1.Tenants/List`:
          return route.fulfill({ json: { items: [organization] } });
        case `${provider}/ai_grid.v1.Tenants/Get`: {
          const { id } = JSON.parse(
            url.searchParams.get('message') ?? request.postData() ?? '{}',
          ) as { id?: string };
          if (id !== organization.id) {
            throw new Error(`Unexpected organization ID ${id}`);
          }
          return route.fulfill({ json: { object: organization } });
        }
        case `${provider}/ai_grid.v1.Models/ListPlacementClusters`:
          return route.fulfill({ json: { clusters: ['site-a'] } });
        case `${provider}/perses/api/api/v1/projects/ai-grid/dashboards`:
          return route.fulfill({ json: dashboards });
        case `${provider}/perses/api/api/v1/projects/ai-grid/datasources`:
        case `${provider}/perses/api/api/v1/globaldatasources`:
          return route.fulfill({ json: [] });
        default:
          unexpected.push(`${request.method()} ${request.url()}`);
          return route.abort();
      }
    });

    await provide({
      mount,
      provider,
      requests,
      shell,
      useTenantSession: () => {
        tenantSession = true;
      },
      setAccess: (next) => {
        access = next;
      },
    });
    expect(
      unexpected,
      'Requests must stay on the expected document, assets, provider, or Perses boundary',
    ).toEqual([]);
  },
});

export { expect };
