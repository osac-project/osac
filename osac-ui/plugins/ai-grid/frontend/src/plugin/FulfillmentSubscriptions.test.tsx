import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';
import '../pages/subscriptions/SubscriptionsPage';
import '../pages/subscriptions/ViewSubscriptionPage';
import '../pages/models/ModelDetailsPage';

const mount = '/extensions/ai-grid';
const prefix = '/api/plugin/ai-grid-provider-console';
const subscriptionsRpc = '/api/fulfillment/osac.public.v1.Subscriptions';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';
const tenantRpc = '/api/fulfillment/osac.public.v1.Tenants';
const listPath = `${mount}/subscriptions`;

interface ReadRequest {
  id?: string;
  offset?: number;
  limit?: number;
  order?: string;
  filter?: string;
}

type Source = 'provider' | 'fulfillment';
const setup = (
  path: string,
  reply: (path: string, input: ReadRequest) => Response,
  models: Source = 'provider',
  subscriptions: Source = 'fulfillment',
) => {
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (url: string, request?: RequestInit) => {
    const { pathname, searchParams } = new URL(url, window.location.origin);
    requests.push(pathname);
    if (pathname === `${prefix}/api/v1/user`) {
      return Response.json({ data: { username: 'test-admin', groups: [], isProviderAdmin: true } });
    }
    if (pathname === `${prefix}/api/v1/config` || pathname === `${prefix}/api/v1/provider-config`) {
      return Response.json({
        data: {
          fakeBackend: true,
          apiRouting: JSON.stringify({
            models,
            subscriptions,
            writesPaused: ['subscriptions'],
            tenants: 'fulfillment',
            tenantOrganizationIds: { 'tenant-a': 'org-a' },
          }),
        },
      });
    }
    const body = searchParams.get('message') ?? (await new Response(request?.body).text());
    return reply(pathname, JSON.parse(body || '{}') as ReadRequest);
  });
  render(
    <MemoryRouter initialEntries={[path]}>
      <AIGridContextProvider>
        <Routes>
          <Route path="/extensions/ai-grid/*" element={<AIGridRoutes />} />
        </Routes>
      </AIGridContextProvider>
    </MemoryRouter>,
  );
  return requests;
};

const subscription = (id: string, name: string) => ({
  id,
  metadata: { name: id, annotations: { 'openshift.io/display-name': name } },
  spec: { organization: { id: 'tenant-a' }, owner: { groups: ['researchers'] } },
  status: { phase: 'Active' },
});

const tenant = { id: 'tenant-a', metadata: { name: 'Research organization' } };
const tenantList = () => Response.json({ size: 1, total: 1, items: [tenant] });

afterEach(() => {
  cleanup();
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

it('shows later public subscription pages with the existing text filter and sort', async () => {
  const user = userEvent.setup();
  const pages: ReadRequest[] = [];
  const requests = setup(listPath, (path, input) => {
    if (path === `${tenantRpc}/List`) return tenantList();
    if (path === `${tenantRpc}/Get`) return Response.json({ object: tenant });
    if (path === `${subscriptionsRpc}/List`) {
      pages.push(input);
      const item = input.offset === 0 ? subscription('alpha', 'Zulu team') : subscription('beta', 'Alpha team');
      return Response.json({ size: 1, total: 2, items: [item] });
    }
    throw new Error(`Unexpected request to ${path}`);
  });

  const table = await screen.findByRole('grid', { name: 'Subscriptions' });
  await within(table).findByRole('link', { name: 'Alpha team' });
  expect(
    within(table)
      .getAllByRole('link', { name: / team$/ })
      .map((link) => link.textContent),
  ).toEqual(['Alpha team', 'Zulu team']);
  expect(pages).toEqual([
    { offset: 0, limit: 100, order: 'id' },
    { offset: 1, limit: 100, order: 'id' },
  ]);

  await user.type(screen.getByRole('textbox', { name: 'Filter by name, ID, or description' }), 'alpha team');
  expect(within(table).getByRole('link', { name: 'Alpha team' })).toBeVisible();
  expect(within(table).queryByRole('link', { name: 'Zulu team' })).not.toBeInTheDocument();
  expect(screen.queryByRole('link', { name: 'Create subscription' })).not.toBeInTheDocument();
  expect(requests).not.toContain(`${prefix}/ai_grid.v1.Subscriptions/List`);
});

it('follows stable model and tenant IDs and displays public subscription readiness', async () => {
  const user = userEvent.setup();
  const ref = {
    name: 'serving-ref',
    namespace: 'maas',
    modelId: 'granite',
    displayName: 'Granite',
    tokenRateLimits: [{ limit: '120', window: '1m' }],
  };
  const model = { id: 'granite', metadata: { name: 'granite' } };
  const account = subscription('research', 'Research access');
  const result = {
    ...account,
    spec: { ...account.spec, owner: { groups: ['researchers'], users: ['service-user'] }, modelRefs: [ref] },
    status: {
      ...account.status,
      tokenRateLimitStatuses: [{ model: 'serving-ref', ref: { name: 'research-limit', ready: true } }],
    },
  };
  const requests = setup(
    `${listPath}/view/research`,
    (path, input) => {
      if (path === `${tenantRpc}/List`) return tenantList();
      if (path === `${tenantRpc}/Get`) {
        expect(input.id).toBe('tenant-a');
        return Response.json({ object: tenant });
      }
      if (path === `${subscriptionsRpc}/Get`) {
        expect(input.id).toBe('research');
        return Response.json({
          object: result,
          authPolicies: [{ id: 'research-policy', phase: 'Active' }],
          modelRegistrations: [{ name: 'serving-ref', namespace: 'maas', phase: 'Ready' }],
        });
      }
      if (path === `${subscriptionsRpc}/List`) {
        expect(input.filter).toBe('this.spec.model_refs.exists(r, r.model_id == "granite")');
        return Response.json({ items: [result], size: 1, total: 1 });
      }
      if (path === `${modelsRpc}/Get`) {
        expect(input.id).toBe('granite');
        return Response.json({ object: model });
      }
      if (path === `${prefix}/ai_grid.v1.Clusters/List`) {
        return Response.json({ code: 'unavailable', message: 'Cluster inventory unavailable' }, { status: 503 });
      }
      throw new Error(`Unexpected request to ${path}`);
    },
    'fulfillment',
  );

  expect(await screen.findByRole('heading', { name: 'Research access', level: 1 })).toBeVisible();
  expect(await screen.findByRole('link', { name: 'Research organization' })).toHaveAttribute(
    'href',
    '/admin/tenants/tenant-a',
  );
  expect(screen.getByText('research-policy')).toBeVisible();
  expect(screen.getByText('research-limit')).toBeVisible();
  expect(screen.getByText('service-user')).toBeVisible();
  const models = screen.getByRole('grid', { name: 'subscription models' });
  expect(within(models).getByText('Ready')).toBeVisible();
  expect(models).toHaveTextContent('120');
  expect(screen.queryByRole('button', { name: 'Actions for Research access' })).not.toBeInTheDocument();
  const granite = within(models).getByRole('link', { name: 'Granite' });
  expect(granite).toHaveAttribute('href', `${mount}/models/view/granite`);
  await user.click(granite);
  expect(await screen.findByRole('heading', { name: 'granite', level: 1 })).toBeVisible();
  await user.click(await screen.findByRole('link', { name: 'Research access' }));
  expect(await screen.findByRole('heading', { name: 'Research access', level: 1 })).toBeVisible();
  expect(requests.some((path) => path.startsWith(`${prefix}/ai_grid.v1.Subscriptions/`))).toBe(false);
});

it('shows Git persistence without claiming live subscription or policy readiness', async () => {
  const user = userEvent.setup();
  const account = subscription('research', 'Research access');
  const ready = {
    type: 'Ready',
    status: 'CONDITION_STATUS_TRUE',
    reason: 'SavedToGit',
    message: 'Saved to Git; MaaS Hub catalog observations are unavailable, so live status cannot be mirrored.',
  };
  const result = {
    ...account,
    spec: { ...account.spec, modelRefs: [{ name: 'granite', namespace: 'models-as-a-service' }] },
    status: {
      phase: 'Active',
      conditions: [ready, { type: 'Mirrored', status: 'CONDITION_STATUS_FALSE', reason: 'ObservationsUnavailable' }],
    },
  };
  setup(listPath, (path) => {
    if (path === `${tenantRpc}/List`) return tenantList();
    if (path === `${tenantRpc}/Get`) return Response.json({ object: tenant });
    if (path === `${subscriptionsRpc}/List`) return Response.json({ items: [result], size: 1, total: 1 });
    if (path === `${subscriptionsRpc}/Get`) {
      return Response.json({
        object: result,
        authPolicies: [{ id: 'research-policy' }],
        modelRegistrations: [
          {
            name: 'granite',
            namespace: 'models-as-a-service',
            conditions: [{ ...ready, status: 'CONDITION_STATUS_UNSPECIFIED' }],
          },
        ],
      });
    }
    throw new Error(`Unexpected request to ${path}`);
  });

  const link = await screen.findByRole('link', { name: 'Research access' });
  expect(within(screen.getByRole('grid', { name: 'Subscriptions' })).getByText('Saved to Git')).toBeVisible();
  await user.click(link);
  expect(await screen.findByRole('heading', { name: 'Research access', level: 1 })).toBeVisible();
  expect(within(screen.getByTestId('subscription-phase')).getByText('Saved to Git')).toBeVisible();
  expect(within(screen.getByTestId('subscription-auth-policies')).getByText('Unknown')).toBeVisible();
  expect(within(screen.getByRole('grid', { name: 'subscription models' })).getByText('Saved to Git')).toBeVisible();
  expect(screen.queryByText('Active')).not.toBeInTheDocument();
});

it.each([
  [listPath, 'List', 403, 'permission_denied', 'No access'],
  [listPath, 'List', 503, 'unavailable', 'Unable to load subscriptions'],
  [`${listPath}/view/missing`, 'Get', 403, 'permission_denied', 'No access'],
  [`${listPath}/view/missing`, 'Get', 404, 'not_found', 'Subscription not found'],
  [`${listPath}/view/missing`, 'Get', 503, 'unavailable', 'Unable to load subscription'],
])('shows %s %s failures from the public source without fallback', async (path, rpc, status, code, title) => {
  const requests = setup(path, (url) => {
    if (url === `${tenantRpc}/List`) return tenantList();
    if (url === `${subscriptionsRpc}/${rpc}`) return Response.json({ code, message: 'Fixture response' }, { status });
    throw new Error(`Unexpected request to ${url}`);
  });

  expect(await screen.findByRole('heading', { name: title })).toBeVisible();
  expect(requests).toContain(`${subscriptionsRpc}/${rpc}`);
  expect(requests.some((url) => url.startsWith(`${prefix}/ai_grid.v1.Subscriptions/`))).toBe(false);
});

it('keeps public subscription editing unavailable when the model source is the provider', async () => {
  const requests = setup(`${listPath}/edit/research`, (path) => {
    throw new Error(`Unexpected request to ${path}`);
  });
  expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeVisible();
  expect(requests.some((path) => path.startsWith(subscriptionsRpc))).toBe(false);
});

it('keeps public subscription reads disabled in a production plugin', async () => {
  vi.stubEnv('DEV', false);
  const requests = setup(listPath, (path) => {
    throw new Error(`Unexpected request to ${path}`);
  });
  expect(await screen.findByRole('heading', { name: 'Unable to load AI grid API configuration' })).toBeVisible();
  expect(requests.some((path) => path.startsWith(subscriptionsRpc))).toBe(false);
});

it.each([
  ['provider', 'fulfillment'],
  ['fulfillment', 'provider'],
] as const)(
  'does not join subscriptions to Models from a different source (%s / %s)',
  async (models, subscriptions) => {
    const user = userEvent.setup();
    const subRpc = subscriptions === 'fulfillment' ? subscriptionsRpc : `${prefix}/ai_grid.v1.Subscriptions`;
    const modelRpc = models === 'fulfillment' ? modelsRpc : `${prefix}/ai_grid.v1.Models`;
    const account = subscription('research', 'Research access');
    const result = {
      ...account,
      spec: {
        ...account.spec,
        modelRefs: [{ name: 'serving-ref', namespace: 'maas', modelId: 'granite', displayName: 'Granite' }],
      },
    };

    const subscriptionRequests = setup(
      listPath,
      (path) => {
        if (path === `${tenantRpc}/List`) return tenantList();
        if (path === `${tenantRpc}/Get`) return Response.json({ object: tenant });
        if (path === `${subRpc}/List`) return Response.json({ items: [result], size: 1, total: 1 });
        if (path === `${subRpc}/Get`) return Response.json({ object: result });
        throw new Error(`Unexpected request to ${path}`);
      },
      models,
      subscriptions,
    );
    const title = await screen.findByRole('link', { name: 'Research access' });
    await user.click(within(screen.getByTestId('subscription-models')).getByRole('button'));
    const expansion = screen.getByTestId('subscription-models-expanded-panel');
    expect(within(expansion).getByText('Granite')).toBeVisible();
    expect(within(expansion).queryByRole('link', { name: 'Granite' })).not.toBeInTheDocument();
    await user.click(title);
    const detail = await screen.findByRole('grid', { name: 'subscription models' });
    expect(within(detail).getByText('Granite')).toBeVisible();
    expect(within(detail).queryByRole('link', { name: 'Granite' })).not.toBeInTheDocument();
    expect(subscriptionRequests).not.toContain(`${modelRpc}/List`);

    cleanup();
    const modelRequests = setup(
      `${mount}/models/view/granite`,
      (path) => {
        if (path === `${modelRpc}/Get`)
          return Response.json({ object: { id: 'granite', metadata: { name: 'granite' } } });
        if (path === `${prefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
        throw new Error(`Unexpected request to ${path}`);
      },
      models,
      subscriptions,
    );
    expect(await screen.findByRole('heading', { level: 1, name: 'granite' })).toBeVisible();
    expect(screen.queryByRole('link', { name: 'Research access' })).not.toBeInTheDocument();
    expect(modelRequests).not.toContain(`${subRpc}/List`);
  },
);
