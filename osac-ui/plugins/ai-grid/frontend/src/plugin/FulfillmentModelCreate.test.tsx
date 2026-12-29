import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, expect, it, vi } from 'vitest';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';
import { watchesKey } from '../notifications/storageKeys';

const base = '/extensions/ai-grid/models';
const prefix = '/api/plugin/ai-grid-provider-console';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';

type Fixture = {
  apiRouting?: string;
  placement?: (targets: string[]) => Response;
  create?: (model: object) => Response;
};

const setup = (path = base, fixture: Fixture = {}) => {
  const requests: string[] = [];
  let targets = ['public-target'];
  let catalog: object[] = [];
  const writes: object[] = [];
  vi.stubGlobal('fetch', async (input: string, init?: RequestInit) => {
    const { pathname } = new URL(input, window.location.origin);
    requests.push(pathname);
    if (pathname === `${prefix}/api/v1/user`) {
      return Response.json({ data: { username: 'test-admin', groups: [], isProviderAdmin: true } });
    }
    if (pathname === `${prefix}/api/v1/provider-config`) {
      return Response.json({
        data: {
          fakeBackend: true,
          apiRouting: fixture.apiRouting ?? '{"models":"fulfillment"}',
          models: {
            hardware: [
              {
                id: 'cpu',
                label: 'CPU',
                image: 'registry.example/runtime:v1',
                env: { EXAMPLE_MODE: 'cpu' },
                defaults: { cpu: '2', memory: '4Gi' },
              },
            ],
          },
        },
      });
    }
    if (pathname === `${prefix}/ai_grid.v1.Clusters/List`) {
      return Response.json({
        items: [
          { id: 'public-target', metadata: { labels: { location: 'not-the-name' } }, status: { aiGridMember: true } },
          { id: 'provider-only', status: { aiGridMember: true } },
        ],
      });
    }
    if (pathname === `${modelsRpc}/List`) return Response.json({ items: catalog, total: catalog.length });
    if (pathname === `${modelsRpc}/Get`) {
      return catalog.length
        ? Response.json({ object: { ...catalog[0], metadata: { version: 1 } } })
        : Response.json({ code: 'not_found', message: 'No model exists' }, { status: 404 });
    }
    if (pathname === `${modelsRpc}/ListPlacementClusters`)
      return fixture.placement?.(targets) ?? Response.json({ clusters: targets });
    if (pathname === `${modelsRpc}/ListLocations`) return Response.json({ locations: targets });
    if (pathname === `${modelsRpc}/Create`) {
      const request: { object: object } = JSON.parse(await new Response(init?.body).text());
      writes.push(request);
      if (fixture.create) return fixture.create(request.object);
      catalog = [request.object];
      return Response.json({ object: request.object });
    }
    throw new Error(`Unexpected request to ${pathname}`);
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
  return {
    requests,
    writes,
    setTargets: (next: string[]) => {
      targets = next;
    },
  };
};

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

const toDeployment = async (user: ReturnType<typeof userEvent.setup>, uri = 'hf://fixture/model') => {
  await user.type(await screen.findByRole('textbox', { name: /Model URI/ }), uri);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  const name = await screen.findByRole('textbox', { name: 'Model name' });
  await user.clear(name);
  await user.type(name, 'Fixture model');
};

const selectTarget = async (user: ReturnType<typeof userEvent.setup>) => {
  await user.click(await screen.findByRole('combobox', { name: 'Clusters' }));
  expect(screen.queryByRole('option', { name: /provider-only|not-the-name/ })).not.toBeInTheDocument();
  await user.click(await screen.findByRole('option', { name: 'public-target' }));
  await user.keyboard('{Escape}');
  await waitFor(() => expect(screen.getByRole('button', { name: 'Next' })).toBeEnabled());
  await user.click(screen.getByRole('button', { name: 'Next' }));
};

it('creates from the shared wizard and refreshes the public catalog', async () => {
  const user = userEvent.setup();
  const { requests, writes } = setup();
  await user.click(await screen.findByRole('link', { name: 'Deploy model' }));
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    object: {
      id: 'fixture-model',
      metadata: { name: 'fixture-model' },
      spec: {
        model: { uri: 'hf://fixture/model' },
        replicas: 1,
        main: {
          image: 'registry.example/runtime:v1',
          requests: { cpu: '2', memory: '4Gi' },
          env: [{ name: 'EXAMPLE_MODE', value: 'cpu' }],
        },
        placement: {
          labelSelector: { matchExpressions: [{ key: 'name', operator: 'In', values: ['public-target'] }] },
        },
        rollout: { strategy: 'MODEL_ROLLOUT_STRATEGY_ALL' },
      },
    },
  });
  expect(await screen.findByRole('link', { name: 'Fixture model' })).toBeVisible();
  const create = requests.indexOf(`${modelsRpc}/Create`);
  expect(requests.slice(create + 1)).toContain(`${modelsRpc}/List`);
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it('deploys a public model from HTTPS with zero fixed replicas', async () => {
  const user = userEvent.setup();
  const { writes } = setup(`${base}/deploy`);
  const uri = 'https://models.example/model';
  await toDeployment(user, uri);
  const replicas = screen.getByRole('spinbutton', { name: 'Replicas' });
  await user.clear(replicas);
  await user.type(replicas, '0');
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  await user.click(screen.getByRole('button', { name: 'Deploy' }));

  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    object: {
      spec: {
        model: { uri },
        replicas: 0,
        placement: {
          labelSelector: { matchExpressions: [{ key: 'name', operator: 'In', values: ['public-target'] }] },
        },
      },
    },
  });
  expect(writes[0]).not.toHaveProperty('object.spec.scaling');
});

it('validates KEDA triggers and sends scaling without a replica count', async () => {
  const user = userEvent.setup();
  const { writes } = setup(`${base}/deploy`);
  await toDeployment(user);
  await user.type(screen.getByRole('textbox', { name: 'Serving runtime' }), 'fixture-runtime');
  await user.click(screen.getByRole('checkbox', { name: 'Autoscale with KEDA' }));
  const next = screen.getByRole('button', { name: 'Next' });
  expect(next).toBeDisabled();
  const triggers = screen.getByRole('textbox', { name: 'KEDA triggers' });
  const invalidTriggers = '[{"type":"","metadata":{}}]';
  await user.click(triggers);
  await user.paste(invalidTriggers);
  expect(triggers).toHaveValue(invalidTriggers);
  expect(next).toBeDisabled();
  await user.clear(triggers);
  await user.paste('[{"type":"cpu","metadata":{"value":"60"}}]');
  const minimum = screen.getByRole('spinbutton', { name: 'Minimum replicas' });
  await user.clear(minimum);
  await user.type(minimum, '7');
  expect(next).toBeDisabled();
  await user.clear(minimum);
  await user.type(minimum, '1');
  expect(next).toBeEnabled();
  await user.click(next);
  await selectTarget(user);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    object: {
      spec: {
        runtime: 'fixture-runtime',
        scaling: { keda: true, minReplicas: 1, maxReplicas: 3, triggers: [{ type: 'cpu', metadata: { value: '60' } }] },
      },
    },
  });
  expect(writes[0]).not.toHaveProperty('object.spec.replicas');
});

it('keeps provider inventory as enrichment when the public placement list is empty', async () => {
  const user = userEvent.setup();
  const { setTargets, requests } = setup(`${base}/deploy`);
  setTargets([]);
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  expect(await screen.findByText('No clusters available')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Next' })).toBeDisabled();
  expect(requests).toContain(`${prefix}/ai_grid.v1.Clusters/List`);
  expect(requests).not.toContain(`${modelsRpc}/Create`);
});

it('rejects a selected target that stops being eligible before Create', async () => {
  const user = userEvent.setup();
  const { setTargets, writes } = setup(`${base}/deploy`);
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  setTargets([]);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  expect(await screen.findByText(/Selected clusters are no longer available: public-target/)).toBeVisible();
  expect(writes).toEqual([]);
});

it('holds Create when the public placement service reports a cluster name twice', async () => {
  const user = userEvent.setup();
  const { setTargets, writes } = setup(`${base}/deploy`);
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  setTargets(['public-target', 'public-target']);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  expect(
    await screen.findByText(
      'Placement requires unique cluster names. The service returned duplicate names for public-target.',
    ),
  ).toBeVisible();
  expect(writes).toEqual([]);
});

it('uses deprecated public locations as cluster names when placement is unimplemented', async () => {
  const user = userEvent.setup();
  const { requests } = setup(`${base}/deploy`, {
    placement: () => Response.json({ code: 'unimplemented', message: 'Placement method unavailable' }, { status: 501 }),
  });
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  expect(await screen.findByRole('link', { name: 'Fixture model' })).toBeVisible();
  expect(requests).toContain(`${modelsRpc}/ListLocations`);
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it('holds an uncertain Create at the public origin without retry or provider read-back', async () => {
  const user = userEvent.setup();
  const { requests, writes } = setup(`${base}/deploy`, {
    create: () => Response.json({ code: 'unavailable', message: 'The response was lost' }, { status: 503 }),
  });
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  expect(await screen.findByText('Request sent for model Fixture model')).toBeVisible();
  expect(JSON.parse(window.sessionStorage.getItem(watchesKey('test-admin')) ?? '[]')).toContainEqual(
    expect.objectContaining({ origin: 'fulfillment', subject: 'model', id: 'fixture-model', stage: 'readback' }),
  );
  expect(writes).toHaveLength(1);
  await waitFor(() => expect(requests).toContain(`${modelsRpc}/Get`));
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it('never sends Create while Models writes are paused', async () => {
  const user = userEvent.setup();
  const { writes } = setup(`${base}/deploy`, { apiRouting: '{"models":"fulfillment","writesPaused":["models"]}' });
  await toDeployment(user);
  await user.click(screen.getByRole('button', { name: 'Next' }));
  await selectTarget(user);
  await user.click(await screen.findByRole('button', { name: 'Deploy' }));

  expect(await screen.findByText('Writes to models are paused.')).toBeVisible();
  expect(writes).toEqual([]);
});

it('keeps the Fulfillment deploy route disabled in production', async () => {
  vi.stubEnv('DEV', false);
  const { requests } = setup(`${base}/deploy`);

  expect(await screen.findByRole('heading', { name: 'Unable to load AI grid API configuration' })).toBeVisible();
  expect(requests.some((path) => path.startsWith(modelsRpc))).toBe(false);
});
