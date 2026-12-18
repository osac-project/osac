import { Code, createClient, createRouterTransport } from '@connectrpc/connect';
import { Models } from '../gen-fulfillment/osac/public/v1/models_service_pb';
import { guardApiRouting, parseApiRouting } from './apiRouting';
import { focusManager } from '@tanstack/react-query';
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, expect, it, vi } from 'vitest';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';

const base = '/extensions/ai-grid/models';
const id = 'fixture-model';
const name = 'Fixture model';
const prefix = '/api/plugin/ai-grid-provider-console';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';
const fixtureModel = {
  id,
  metadata: { name: id, version: 7, annotations: { 'openshift.io/display-name': name, 'fixture/keep': 'retained' } },
  spec: {
    model: { uri: 'hf://fixture/original', name: id },
    runtime: 'vllm',
    main: { image: 'registry.example/runtime:v1', requests: { cpu: '2', memory: '4Gi' } },
    scaling: { keda: true, minReplicas: 2, maxReplicas: 5, triggers: [{ type: 'prometheus' }] },
    router: { managedRoute: true, scheduler: true },
    rollout: { strategy: 'MODEL_ROLLOUT_STRATEGY_ALL' },
    placement: { labelSelector: { matchExpressions: [{ key: 'name', operator: 'In', values: ['public-target'] }] } },
  },
  status: { phase: 'MODEL_PHASE_READY', placement: { selectedClusters: ['public-target'] } },
};

type Fixture = {
  servedName?: string;
  placementByName?: string;
  update?: (input: object) => Response;
  routing?: string;
};

const setup = (path: string, fixture: Fixture = {}) => {
  const requests: string[] = [];
  const updates: object[] = [];
  const deletions: { id: string; resourceVersion: number }[] = [];
  let model = structuredClone(fixtureModel);
  model.spec.model.name = fixture.servedName ?? id;
  let targets = ['public-target', 'other-target'];
  let routing = fixture.routing ?? '{"models":"fulfillment"}';
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const { pathname, searchParams } = new URL(url, window.location.origin);
    requests.push(pathname);
    switch (pathname) {
      case `${prefix}/api/v1/user`:
        return Response.json({ data: { username: 'admin-fixture', groups: [], isProviderAdmin: true } });
      case `${prefix}/api/v1/provider-config`:
        return Response.json({ data: { apiRouting: routing } });
      case `${prefix}/ai_grid.v1.Clusters/List`:
        return Response.json({ items: [{ id: 'public-target', status: { aiGridMember: true } }] });
      case `${modelsRpc}/List`:
        return Response.json({ items: [model], size: 1, total: 1 });
      case `${modelsRpc}/Get`: {
        expect(JSON.parse(searchParams.get('message') ?? (await new Response(init?.body).text()))).toEqual({ id });
        const object = fixture.placementByName
          ? {
              ...model,
              spec: { ...model.spec, placement: { labelSelector: { matchLabels: { name: fixture.placementByName } } } },
              status: { phase: 'MODEL_PHASE_PENDING' },
            }
          : model;
        return Response.json({ object });
      }
      case `${modelsRpc}/ListPlacementClusters`:
        return Response.json({ clusters: targets });
      case `${modelsRpc}/Update`: {
        const input: { object: { spec: { model: typeof fixtureModel.spec.model } } } = JSON.parse(
          await new Response(init?.body).text(),
        );
        updates.push(input);
        if (fixture.update) return fixture.update(input);
        model = {
          ...model,
          metadata: { ...model.metadata, version: model.metadata.version + 1 },
          spec: { ...model.spec, model: input.object.spec.model },
        };
        return Response.json({ object: model });
      }
      case `${modelsRpc}/Delete`: {
        const input: { id: string; resourceVersion: number } = JSON.parse(await new Response(init?.body).text());
        deletions.push(input);
        return Response.json({});
      }
      default:
        throw new Error(`Unexpected request to ${pathname}`);
    }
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
    updates,
    deletions,
    setRouting: (next: string) => {
      routing = next;
    },
    setTargets: (next: string[]) => {
      targets = next;
    },
    setVersion: (version: number) => {
      model = { ...model, metadata: { ...model.metadata, version } };
    },
  };
};

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  focusManager.setFocused(undefined);
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

const openAction = async (user: ReturnType<typeof userEvent.setup>, action: 'Edit' | 'Delete') => {
  await user.click(await screen.findByRole('button', { name: `Actions for ${name}` }));
  await user.click(screen.getByRole('menuitem', { name: action }));
};

const changeUri = async (user: ReturnType<typeof userEvent.setup>) => {
  await openAction(user, 'Edit');
  const uri = await screen.findByRole('textbox', { name: /^Model URI/ });
  expect(uri).toHaveValue('hf://fixture/original');
  await user.clear(uri);
  await user.type(uri, 'hf://fixture/revised');
  await user.click(
    within(screen.getByRole('navigation', { name: 'Wizard steps' })).getByRole('button', { name: 'Review' }),
  );
};

it('updates the public model with the locked version and preserves fields outside the mask', async () => {
  const user = userEvent.setup();
  const { requests, updates, setVersion } = setup(`${base}/view/${id}`);
  expect(await screen.findByRole('heading', { level: 1, name })).toBeVisible();
  setVersion(9);
  await changeUri(user);
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  await screen.findByRole('heading', { level: 1, name });
  expect(await screen.findByText('hf://fixture/revised')).toBeVisible();
  expect(updates).toEqual([
    {
      object: {
        id,
        metadata: { name: id, version: 9 },
        spec: { model: { uri: 'hf://fixture/revised', name: id } },
      },
      updateMask: 'spec.model',
      lock: true,
    },
  ]);
  expect(screen.getByText('Autoscaled')).toBeVisible();
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it.each([
  [
    'aborted',
    409,
    'Model version changed',
    'This model was changed by another user. Reload the page to edit the latest version.',
  ],
  ['invalid_argument', 400, 'That image is unsupported', 'That image is unsupported'],
  ['permission_denied', 403, 'Updating this model is denied', 'Updating this model is denied'],
])('keeps the edited draft after a public update replies %s', async (code, status, message, expected) => {
  const user = userEvent.setup();
  const { requests, updates } = setup(`${base}/view/${id}`, {
    update: () => Response.json({ code, message }, { status }),
  });
  await changeUri(user);
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await screen.findByText(expected)).toBeVisible();
  expect(screen.getByRole('heading', { level: 1, name: 'Edit model' })).toBeVisible();
  expect(screen.getByText('hf://fixture/revised')).toBeVisible();
  expect(updates).toHaveLength(1);
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it('blocks an edit request while Models writes are paused', async () => {
  const user = userEvent.setup();
  const { requests, updates } = setup(`${base}/view/${id}`, {
    routing: '{"models":"fulfillment","writesPaused":["models"]}',
  });
  await changeUri(user);
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await screen.findByText('Writes to models are paused.')).toBeVisible();
  expect(updates).toEqual([]);
  expect(requests.some((path) => path.includes('/ai_grid.v1.Models/'))).toBe(false);
});

it('does not send a model update if writes pause while its submission is being prepared', async () => {
  const user = userEvent.setup();
  const { requests, setRouting } = setup(`${base}/view/${id}`);
  await changeUri(user);

  let resolveDigest: (digest: ArrayBuffer) => void = () => undefined;
  const pendingDigest = new Promise<ArrayBuffer>((resolve) => {
    resolveDigest = resolve;
  });
  const digest = vi.spyOn(crypto.subtle, 'digest').mockReturnValueOnce(pendingDigest);
  try {
    await user.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() => expect(digest).toHaveBeenCalled());

    setRouting('{"models":"fulfillment","writesPaused":["models"]}');
    focusManager.setFocused(false);
    focusManager.setFocused(true);
    expect(await screen.findByText('Writes are paused for models')).toBeVisible();
  } finally {
    await act(async () => {
      resolveDigest(new ArrayBuffer(32));
      await pendingDigest;
    });
    digest.mockRestore();
  }
  expect(requests).not.toContain(`${modelsRpc}/Update`);
});

it('shows and preserves public name-label placement before any cluster reports', async () => {
  const user = userEvent.setup();
  const { updates } = setup(`${base}/view/${id}`, { placementByName: 'public-target' });
  const deployment = await screen.findByLabelText('Deployment');
  expect(within(deployment).getByText('Serving runtime')).toBeVisible();
  expect(within(deployment).getByText('vllm', { exact: true })).toBeVisible();
  expect(within(deployment).getByText('Requested clusters')).toBeVisible();
  expect(within(deployment).getByText('public-target', { exact: true })).toBeVisible();
  expect(screen.getByText('Waiting for cluster reports')).toBeVisible();

  await openAction(user, 'Edit');
  const wizard = await screen.findByRole('navigation', { name: 'Wizard steps' });
  await user.click(within(wizard).getByRole('button', { name: 'Clusters' }));
  expect(await screen.findByRole('combobox', { name: 'Clusters' })).toBeEnabled();
  expect(screen.getByText('public-target', { exact: true })).toBeVisible();
  expect(updates).toEqual([]);
});

it('holds a placement change when the selected cluster name becomes ambiguous', async () => {
  const user = userEvent.setup();
  const { updates, setTargets } = setup(`${base}/view/${id}`);
  await openAction(user, 'Edit');
  const wizard = within(await screen.findByRole('navigation', { name: 'Wizard steps' }));
  await user.click(wizard.getByRole('button', { name: 'Clusters' }));
  await user.click(await screen.findByRole('combobox', { name: 'Clusters' }));
  await user.click(await screen.findByRole('option', { name: 'other-target' }));
  await user.keyboard('{Escape}');
  await user.click(wizard.getByRole('button', { name: 'Review' }));
  setTargets(['public-target', 'other-target', 'other-target']);
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(
    await screen.findByText(
      'Placement requires unique cluster names. The service returned duplicate names for other-target.',
    ),
  ).toBeVisible();
  expect(updates).toEqual([]);
});

it('blocks deletion across mixed catalogs without reading unrelated subscription IDs', async () => {
  const user = userEvent.setup();
  const { deletions, requests } = setup(`${base}/view/${id}`);
  await openAction(user, 'Delete');
  const dialog = await screen.findByRole('dialog', { name: 'Delete model?' });
  expect(
    within(dialog).getByText('Model and subscription APIs must use the same service to delete models.'),
  ).toBeVisible();
  expect(within(dialog).getByRole('button', { name: 'Delete' })).toHaveAttribute('aria-disabled', 'true');
  expect(within(dialog).queryByLabelText(`Type ${name} to confirm deletion:`)).toBeNull();
  await user.click(within(dialog).getByRole('button', { name: 'Delete' }));
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  await waitFor(() => expect(dialog).not.toBeInTheDocument());
  expect(deletions).toEqual([]);
  expect(requests.some((path) => path.includes('.Subscriptions/'))).toBe(false);
});

it('rejects a direct public Delete before the RPC when Subscriptions still use the provider', async () => {
  const remove = vi.fn(() => ({}));
  const routing = parseApiRouting('{"models":"fulfillment"}');
  const transport = createRouterTransport((router) => router.service(Models, { delete: remove }), {
    transport: { interceptors: [guardApiRouting(routing, 'fulfillment')] },
  });

  await expect(createClient(Models, transport).delete({ id, resourceVersion: 7 })).rejects.toMatchObject({
    code: Code.FailedPrecondition,
    rawMessage: 'Model and subscription APIs must use the same service to delete models.',
  });
  expect(remove).not.toHaveBeenCalled();
});

it('keeps a conflicting legacy served name and blocks a public update', async () => {
  const user = userEvent.setup();
  const { updates } = setup(`${base}/view/${id}`, { servedName: 'legacy-name' });
  await changeUri(user);
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByText(/Fulfillment requires the serving name to match the resource name/)).toBeVisible();
  expect(updates).toEqual([]);
});
