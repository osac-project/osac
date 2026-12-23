import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { type InitialEntry, MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';
import { focusManager } from '@tanstack/react-query';

import { deferred } from '../__tests__/render';
import { useConsoleSession } from '../context/useConsoleSession';
import { useBackgroundWrites } from '../notifications/useBackgroundWrites';
import { useNotifications } from '../notifications/useNotifications';
import { notificationsKey, watchesKey } from '../notifications/storageKeys';
import { READBACK_POLL_MS } from '../notifications/writeWatches';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';

const modelsUrl = '/extensions/ai-grid/models';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';

const consolePrefix = '/api/plugin/ai-grid-provider-console';
const userPath = `${consolePrefix}/api/v1/user`;
const configPath = `${consolePrefix}/api/v1/provider-config`;
const clustersList = `${consolePrefix}/ai_grid.v1.Clusters/List`;
const fulfillmentRouting = '{"models":"fulfillment"}';
let apiRouting: string | undefined;

const setup = (
  path: InitialEntry,
  isProviderAdmin: boolean,
  reply: (path: string, init?: RequestInit, search?: URLSearchParams) => Response | Promise<Response>,
  children?: React.ReactNode,
  observeConfig = false,
  replyUser = () => Response.json({ data: { username: 'tester', groups: [], isProviderAdmin } }),
) => {
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
    const { pathname: requestPath, searchParams } = new URL(url, window.location.origin);
    if (requestPath === userPath) {
      return replyUser();
    }
    if (requestPath === configPath && !observeConfig) return Response.json({ data: { fakeBackend: true, apiRouting } });
    requests.push(requestPath);
    return reply(requestPath, init, searchParams);
  });
  render(
    <MemoryRouter initialEntries={['/clusters', path]} initialIndex={1}>
      <AIGridContextProvider>
        <CurrentLocation />
        <BackButton />
        {children}
        <Routes>
          <Route path="/extensions/ai-grid/*" element={<AIGridRoutes />} />
          <Route path="/clusters" element={<h1>OSAC clusters</h1>} />
        </Routes>
      </AIGridContextProvider>
    </MemoryRouter>,
  );
  return requests;
};

const CurrentLocation = () => {
  const { pathname, search, hash } = useLocation();
  return (
    <output aria-label="Current path">
      {pathname}
      {search}
      {hash}
    </output>
  );
};

const BackButton = () => {
  const navigate = useNavigate();
  return <button onClick={() => navigate(-1)}>Browser Back</button>;
};
const unexpectedRequest = (path: string): never => {
  throw new Error(`Unexpected request to ${path}`);
};

beforeEach(() => {
  apiRouting = undefined;
});

afterEach(() => {
  cleanup();
  window.sessionStorage.clear();
  vi.useRealTimers();
  focusManager.setFocused(undefined);
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

it.each([
  ['MODEL_PHASE_FAILED', 3, 'Failed'],
  ['MODEL_PHASE_PARTIALLY_AVAILABLE', 4, 'Partially ready'],
])('renders %s on the Fulfillment list and detail pages', async (jsonPhase, wireNumber, label) => {
  apiRouting = fulfillmentRouting;
  const model = {
    id: 'draft-model',
    spec: { model: { uri: 'hf://example/model' }, baseRefs: ['default'] },
    status: { placement: { selectedClusters: ['site-a'] } },
  };
  const requests = setup(modelsUrl, true, (path) => {
    if (path === `${modelsRpc}/List`) {
      return Response.json({ items: [{ ...model, status: { ...model.status, phase: jsonPhase } }] });
    }
    if (path === `${modelsRpc}/Get`) {
      return Response.json({ object: { ...model, status: { ...model.status, phase: wireNumber } } });
    }
    if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
    return unexpectedRequest(path);
  });

  const modelLink = await screen.findByRole('link', { name: 'draft-model' }, { timeout: 3000 });
  expect(screen.getByTestId('model-deployments-table')).toBeVisible();
  expect(modelLink).toHaveAttribute('href', `${modelsUrl}/view/draft-model`);
  expect(screen.getByRole('cell', { name: `${label} for draft-model` })).toBeVisible();
  expect(screen.getByText('site-a')).toBeVisible();
  expect(screen.getByRole('link', { name: 'Deploy model' })).toBeVisible();
  await userEvent.click(modelLink);
  expect(await screen.findByText('hf://example/model')).toBeVisible();
  expect(within(screen.getByTestId('model-phase')).getByText(label)).toBeVisible();
  expect(screen.getByRole('button', { name: 'Actions for draft-model' })).toBeVisible();
  expect(requests.filter((path) => path.startsWith(modelsRpc))).toEqual([`${modelsRpc}/List`, `${modelsRpc}/Get`]);
});

it('uses the existing AI Grid Models API by default', async () => {
  const listPath = `${consolePrefix}/ai_grid.v1.Models/List`;
  const requests = setup(modelsUrl, true, (path) => {
    if (path === listPath) return Response.json({ items: [{ id: 'fake-model' }] });
    if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
    if (path === `${consolePrefix}/api/v1/provider-config`) return Response.json({ data: { fakeBackend: true } });
    return unexpectedRequest(path);
  });

  expect(await screen.findByRole('link', { name: 'fake-model' })).toBeVisible();
  expect(requests).toContain(listPath);
  expect(requests).not.toContain(`${modelsRpc}/List`);
});

it('selects Models at runtime without a build-time setting', async () => {
  const requests = setup(
    modelsUrl,
    true,
    (path) => {
      if (path === configPath) return Response.json({ data: { apiRouting: '{"models":"fulfillment"}' } });
      if (path === `${modelsRpc}/List`) return Response.json({ items: [{ id: 'runtime-model' }] });
      if (path === clustersList) return Response.json({ items: [] });
      return unexpectedRequest(path);
    },
    undefined,
    true,
  );

  expect(await screen.findByRole('link', { name: 'runtime-model' })).toBeVisible();
  expect(requests.filter((path) => path !== clustersList)).toEqual([configPath, `${modelsRpc}/List`]);
});

it('loads the full public Fulfillment model catalog in one request and filters it locally', async () => {
  apiRouting = fulfillmentRouting;
  const listRequests: { offset?: number; limit?: number; order?: string }[] = [];
  setup(modelsUrl, true, async (path, init, search) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path !== `${modelsRpc}/List`) return unexpectedRequest(path);
    listRequests.push(JSON.parse(search?.get('message') ?? (await new Response(init?.body).text())));
    return Response.json({
      total: 2,
      size: 2,
      items: [
        { id: 'granite', status: { placement: { selectedClusters: ['east'] } } },
        {
          id: 'merlin',
          metadata: { annotations: { 'openshift.io/display-name': 'Merlin v2' } },
          status: { placement: { selectedClusters: ['west'] } },
        },
      ],
    });
  });

  expect(await screen.findByRole('link', { name: 'Merlin v2' })).toHaveAttribute('href', `${modelsUrl}/view/merlin`);
  expect(listRequests).toEqual([{ order: 'id' }]);
  const filter = screen.getByRole('textbox', { name: 'Filter models' });
  await userEvent.type(filter, 'west');
  expect(screen.queryByRole('link', { name: 'granite' })).toBeNull();
  expect(screen.getByRole('link', { name: 'Merlin v2' })).toBeVisible();
  await userEvent.clear(filter);
  await userEvent.type(filter, 'merlin v2');
  expect(screen.getByRole('link', { name: 'Merlin v2' })).toBeVisible();
  expect(screen.queryByRole('link', { name: 'granite' })).toBeNull();
});

it('refreshes model details and renders routing, rollout and ingress from Fulfillment', async () => {
  apiRouting = fulfillmentRouting;
  let detailReads = 0;
  const model = {
    id: 'granite',
    spec: {
      model: { uri: 'hf://example/granite', name: 'granite' },
      router: {
        gatewayRefs: [{ name: 'inference', namespace: 'gateway-system' }],
        managedRoute: true,
        scheduler: true,
      },
    },
    status: {
      phase: 'MODEL_PHASE_PARTIALLY_AVAILABLE',
      state: 'MODEL_STATE_PARTIALLY_READY',
      maas: 'MODEL_MAAS_STATE_AVAILABLE',
      placement: { selectedClusters: ['site-a'] },
      clusters: [
        {
          cluster: 'site-a',
          phase: 'MODEL_PHASE_READY',
          deployment: 'MODEL_DEPLOYMENT_STATE_RUNNING',
          sync: 'MODEL_SYNC_STATE_SYNCED',
          state: 'MODEL_STATE_READY',
          viewUrl: 'https://ai.example.net/models/granite',
          viewTarget: 'MODEL_VIEW_TARGET_OPENSHIFT_AI',
        },
      ],
      ingress: [{ cluster: 'ingress-a', state: 'MODEL_MAAS_STATE_AVAILABLE' }],
    },
  };
  setup(`${modelsUrl}/view/granite`, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path !== `${modelsRpc}/Get`) return unexpectedRequest(path);
    detailReads += 1;
    const object = detailReads === 1 ? model : { ...model, status: { ...model.status, state: 'MODEL_STATE_READY' } };
    return Response.json({ object });
  });
  expect(await screen.findByText('hf://example/granite')).toBeVisible();
  expect(screen.getByText('gateway-system/inference')).toBeVisible();
  expect(screen.getByText('ingress-a')).toBeVisible();
  expect(screen.getByRole('link', { name: 'View on site-a in OpenShift AI' })).toHaveAttribute(
    'href',
    'https://ai.example.net/models/granite',
  );
  await userEvent.click(screen.getByRole('button', { name: 'Ready on site-a' }));
  const cluster = await screen.findByRole('dialog', { name: 'granite on site-a' });
  expect(within(cluster).getByText('Running')).toBeVisible();
  expect(within(cluster).getByText('Synced')).toBeVisible();
  await userEvent.keyboard('{Escape}');
  await waitFor(() => expect(cluster).not.toBeInTheDocument());
  expect(within(screen.getByTestId('model-phase')).getByText('Partially ready')).toBeVisible();
  await userEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await within(screen.getByTestId('model-phase')).findByText('Ready')).toBeVisible();
});

it('returns to Models from a Fulfillment response for an absent ID', async () => {
  apiRouting = fulfillmentRouting;
  setup(`${modelsUrl}/view/absent`, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${modelsRpc}/Get`) return Response.json({ code: 'not_found' }, { status: 404 });
    return unexpectedRequest(path);
  });
  expect(await screen.findByRole('heading', { name: 'Model not found' })).toBeVisible();
  expect(screen.getByRole('link', { name: 'Go to Models' })).toHaveAttribute('href', modelsUrl);
});

it.each(['{"models":"other"}', '{"perses":"fulfillment"}'])(
  'rejects unusable API routing %s before a model request',
  async (routing) => {
    apiRouting = routing;
    const requests = setup(modelsUrl, true, unexpectedRequest);
    expect(await screen.findByRole('heading', { name: 'Unable to load AI grid API configuration' })).toBeVisible();
    expect(requests).toEqual([]);
  },
);

it('reconciles a provider operation and rolls back a paused Models switch before a single versioned write', async () => {
  const user = userEvent.setup();
  const provider = `${consolePrefix}/ai_grid.v1.Models`;
  let routing = { models: 'fulfillment', writesPaused: ['models'] };
  const writes: string[] = [];
  const providerReads: string[] = [];
  let finishReadback: () => void = () => undefined;
  const unsettled = new Promise<void>((resolve) => {
    finishReadback = resolve;
  });
  let exists = true;
  window.sessionStorage.setItem(
    watchesKey('tester'),
    JSON.stringify([
      {
        key: 'legacy-write',
        subject: 'model',
        op: 'create',
        id: 'pending-model',
        name: 'Pending model',
        stage: 'sent',
        since: Date.now(),
      },
    ]),
  );
  const pendingModel = { id: 'pending-model', metadata: { name: 'pending-model', version: 2 } };
  const providerModel = { id: 'widget', metadata: { name: 'widget', version: 17 } };
  const requests = setup(
    modelsUrl,
    true,
    async (path, init, search) => {
      if (path === configPath) return Response.json({ data: { apiRouting: JSON.stringify(routing) } });
      if (path === `${modelsRpc}/List`) return Response.json({ items: [{ id: 'fulfillment-only' }] });
      if (path === `${provider}/Get`) {
        const { id } = JSON.parse(search?.get('message') ?? (await new Response(init?.body).text())) as { id: string };
        providerReads.push(id);
        if (id === pendingModel.id) {
          await unsettled;
          return Response.json({ object: pendingModel });
        }
        if (id === providerModel.id) return Response.json({ object: providerModel });
        return unexpectedRequest(`${path} for ${id}`);
      }
      if (path === `${provider}/List`) return Response.json({ items: exists ? [providerModel] : [] });
      if (path === `${provider}/Delete`) {
        writes.push(await new Response(init?.body).text());
        exists = false;
        return Response.json({});
      }
      if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
      if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/List`) return Response.json({ items: [] });
      return unexpectedRequest(path);
    },
    undefined,
    true,
  );

  expect(await screen.findByRole('link', { name: 'fulfillment-only' })).toBeVisible();
  expect(screen.getByText('Writes are paused for models')).toBeVisible();
  await waitFor(() => expect(providerReads).toEqual(['pending-model']));
  expect(requests).not.toContain(`${modelsRpc}/Get`);
  expect(writes).toEqual([]);

  routing = { models: 'provider', writesPaused: [] };
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await user.click(await screen.findByRole('link', { name: 'widget' }));
  expect(screen.queryByRole('link', { name: 'fulfillment-only' })).toBeNull();
  expect(await screen.findByRole('heading', { name: 'widget', level: 1 })).toBeVisible();
  await user.click(await screen.findByRole('button', { name: 'Actions for widget' }));
  await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
  const dialog = await screen.findByRole('dialog', { name: 'Delete model?' });
  await user.type(within(dialog).getByLabelText('Type widget to confirm deletion:'), 'widget');
  const remove = within(dialog).getByRole('button', { name: 'Delete' });
  await waitFor(() => expect(remove).toBeEnabled());
  expect(window.sessionStorage.getItem(watchesKey('tester'))).toContain('"stage":"readback"');
  await user.click(remove);
  try {
    expect(writes).toEqual([]);
    expect(await screen.findByText('An earlier operation must be reconciled before writing to models.')).toBeVisible();
    expect(writes).toEqual([]);
    expect(providerReads).toContain('widget');
  } finally {
    finishReadback();
  }
  expect(await screen.findByText('Model Pending model saved to Git')).toBeVisible();
  await waitFor(() => expect(remove).toBeEnabled());
  await user.click(remove);
  expect(await screen.findByText('Model widget deleted from Git')).toBeVisible();
  expect(writes).toHaveLength(1);
  expect(writes.map((body) => JSON.parse(body))).toEqual([{ id: 'widget', resourceVersion: 17 }]);
  expect(requests).not.toContain(`${modelsRpc}/Delete`);
});

it('keeps writes blocked after an operator cannot verify a pending outcome at its origin', async () => {
  const provider = `${consolePrefix}/ai_grid.v1.Models`;
  let deny = true;
  window.sessionStorage.setItem(
    watchesKey('tester'),
    JSON.stringify([
      {
        key: 'uncertain-write',
        subject: 'model',
        op: 'create',
        id: 'previous-model',
        name: 'Previous model',
        stage: 'readback',
        since: 0,
      },
    ]),
  );
  const requests = setup(modelsUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${provider}/Get` && deny) {
      return Response.json({ code: 'permission_denied', message: 'Outcome visibility denied' }, { status: 403 });
    }
    if (path === `${provider}/List`) {
      return Response.json({ items: [{ id: 'widget', metadata: { name: 'widget', version: 17 } }] });
    }
    if (path === `${provider}/Get`) {
      return Response.json({ object: { id: 'widget', metadata: { name: 'widget', version: 17 } } });
    }
    if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/List`) return Response.json({ items: [] });
    return modelReply('widget')(path);
  });
  await waitFor(() => {
    expect(window.sessionStorage.getItem(watchesKey('tester'))).toContain('"unconfirmed":true');
  });
  deny = false;
  await userEvent.click(await screen.findByRole('link', { name: 'widget' }));
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for widget' }));
  await userEvent.click(screen.getByRole('menuitem', { name: 'Delete' }));
  const dialog = await screen.findByRole('dialog', { name: 'Delete model?' });
  await userEvent.type(within(dialog).getByLabelText('Type widget to confirm deletion:'), 'widget');
  await userEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
  expect(await screen.findByText('An earlier operation must be reconciled before writing to models.')).toBeVisible();
  expect(requests).not.toContain(`${provider}/Delete`);
  expect(requests).not.toContain(`${modelsRpc}/Get`);
});

const RefreshSession = () => {
  const { checkSession } = useConsoleSession();
  return <button onClick={() => checkSession?.()}>Check session</button>;
};

it('retains an unresolved provider update through a session failure and records verified non-application while paused', async () => {
  const user = userEvent.setup();
  const provider = `${consolePrefix}/ai_grid.v1.Models`;
  const writeKey = watchesKey('tester');
  let sessionError = false;
  let paused = false;
  const version = 17;
  const model = { id: 'widget', metadata: { version } };
  const writes: string[] = [];
  window.sessionStorage.setItem(
    writeKey,
    JSON.stringify([
      {
        key: 'stalled-update',
        subject: 'model',
        op: 'update',
        id: 'widget',
        name: 'widget',
        stage: 'readback',
        since: 0,
        version,
        expected: { description: 'Updated description' },
      },
    ]),
  );
  setup(
    modelsUrl,
    true,
    async (path, init) => {
      if (path === configPath) {
        return Response.json({ data: { apiRouting: JSON.stringify({ writesPaused: paused ? ['models'] : [] }) } });
      }
      if (path === `${provider}/List`) return Response.json({ items: [model] });
      if (path === `${provider}/Get`) return Response.json({ object: model });
      if (path === `${provider}/Delete`) {
        writes.push(await new Response(init?.body).text());
        return Response.json({});
      }
      if (path === clustersList || path === `${consolePrefix}/ai_grid.v1.Subscriptions/List`) {
        return Response.json({ items: [] });
      }
      return unexpectedRequest(path);
    },
    <RefreshSession />,
    true,
    () =>
      sessionError
        ? Response.json({ error: { message: 'User check unavailable' } }, { status: 503 })
        : Response.json({ data: { username: 'tester', groups: [], isProviderAdmin: true } }),
  );
  const hold = 'Unconfirmed model operation for widget';
  expect(await screen.findByText(hold)).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Record verified outcome' })).toBeNull();

  sessionError = true;
  await user.click(screen.getByRole('button', { name: 'Check session' }));
  expect(await screen.findByRole('heading', { name: 'Unable to check AI grid access' })).toBeVisible();
  expect(screen.queryByText(hold)).toBeNull();
  expect(window.sessionStorage.getItem(writeKey)).toContain('"unconfirmed":true');

  sessionError = false;
  await user.click(screen.getByRole('button', { name: 'Retry' }));
  expect(await screen.findByText(hold)).toBeVisible();
  await user.click(screen.getByRole('button', { name: 'Recheck at provider' }));
  expect(
    await screen.findByText('The provider read did not confirm the outcome. The write hold is still in effect.'),
  ).toBeVisible();

  paused = true;
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await user.click(await screen.findByRole('button', { name: 'Record verified outcome' }));
  const verification = screen.getByRole('dialog', { name: 'Record verified outcome' });
  expect(within(verification).getByText(/using version 17/)).toBeVisible();
  await user.click(within(verification).getByRole('button', { name: 'Verified not applied' }));
  expect(await screen.findByText('Recorded outcome for model widget')).toBeVisible();
  expect(screen.queryByText(hold)).toBeNull();
  expect(window.sessionStorage.getItem(writeKey)).toBeNull();
  expect(writes).toEqual([]);
  expect(screen.getByText('Writes are paused for models')).toBeVisible();

  paused = false;
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  await waitFor(() => expect(screen.queryByText('Writes are paused for models')).toBeNull());
  await user.click(await screen.findByRole('link', { name: 'widget' }));
  await user.click(await screen.findByRole('button', { name: 'Actions for widget' }));
  await user.click(screen.getByRole('menuitem', { name: 'Delete' }));
  const deletion = await screen.findByRole('dialog', { name: 'Delete model?' });
  await user.type(within(deletion).getByLabelText('Type widget to confirm deletion:'), 'widget');
  await user.click(within(deletion).getByRole('button', { name: 'Delete' }));
  expect(await screen.findByText('Model widget deleted from Git')).toBeVisible();
  expect(writes).toEqual([JSON.stringify({ id: 'widget', resourceVersion: version })]);
});

it('waits for routing on reload before recovering a tokenized subscription under its provider-assigned ID', async () => {
  vi.useFakeTimers();
  const config = deferred<Response>();
  const provider = `${consolePrefix}/ai_grid.v1.Subscriptions`;
  const replay = { object: { id: 'team-a' }, requestToken: 'same-request' };
  const sent: string[] = [];
  window.sessionStorage.setItem(
    watchesKey('tester'),
    JSON.stringify([
      {
        key: 'subscription-create',
        subject: 'subscription',
        op: 'create',
        id: 'team-a',
        name: 'Team A',
        stage: 'sent',
        since: Date.now(),
        expected: { displayName: 'Team A' },
        resend: JSON.stringify(replay),
      },
    ]),
  );
  const requests = setup(
    '/extensions/ai-grid/clusters',
    true,
    async (path, request, search) => {
      if (path === configPath) return config.promise;
      if (path === clustersList) return Response.json({ items: [] });
      if (path === `${provider}/Get`) {
        const { id } = JSON.parse(search?.get('message') ?? (await new Response(request?.body).text())) as {
          id: string;
        };
        const name = id === 'team-a' ? 'Existing subscription' : 'Team A';
        return Response.json({ object: { id, metadata: { annotations: { 'openshift.io/display-name': name } } } });
      }
      if (path === `${provider}/Create`) {
        sent.push(await new Response(request?.body).text());
        return Response.json({ object: { id: 'team-a-2' } });
      }
      return unexpectedRequest(path);
    },
    undefined,
    true,
  );
  await act(async () => vi.advanceTimersByTimeAsync(READBACK_POLL_MS + 1));
  expect(requests).toEqual([configPath]);
  expect(window.sessionStorage.getItem(watchesKey('tester'))).not.toContain('"unconfirmed":true');
  await act(async () => {
    config.resolve(Response.json({ data: {} }));
    await vi.advanceTimersByTimeAsync(READBACK_POLL_MS);
  });
  expect(sent.map((body) => JSON.parse(body))).toEqual([replay]);
  expect(window.sessionStorage.getItem(watchesKey('tester'))).toContain('"id":"team-a-2"');
  expect(await vi.waitFor(() => screen.getByText('Subscription Team A saved to Git'))).toBeVisible();
});

it('shows Fulfillment permission denial without falling back to AI Grid Models', async () => {
  apiRouting = fulfillmentRouting;
  const requests = setup(modelsUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${modelsRpc}/List`) {
      return Response.json({ code: 'permission_denied', message: 'Cloud Provider Admin required' }, { status: 403 });
    }
    return unexpectedRequest(path);
  });

  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests.filter((path) => path !== clustersList)).toEqual([`${modelsRpc}/List`]);
});

it('shows Fulfillment detail denial without falling back to AI Grid Models', async () => {
  apiRouting = fulfillmentRouting;
  const requests = setup(modelsUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${modelsRpc}/List`) return Response.json({ items: [{ id: 'draft-model' }] });
    if (path === `${modelsRpc}/Get`) {
      return Response.json({ code: 'permission_denied', message: 'Cloud Provider Admin required' }, { status: 403 });
    }
    return unexpectedRequest(path);
  });

  await userEvent.click(await screen.findByRole('link', { name: 'draft-model' }));
  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests.filter((path) => path !== clustersList)).toEqual([`${modelsRpc}/List`, `${modelsRpc}/Get`]);
});

it('denies a tenant user before any Models request', async () => {
  const requests = setup(modelsUrl, false, unexpectedRequest);

  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests).toEqual([]);
});

it('shows not found for the plugin Organizations route without a Models request', async () => {
  const path = '/extensions/ai-grid/organizations';
  apiRouting = fulfillmentRouting;
  const requests = setup(path, true, unexpectedRequest);
  expect(await screen.findByText('Page not found')).toBeVisible();
  expect(screen.getByLabelText('Current path')).toHaveTextContent(path);
  expect(requests).toEqual([]);
  expect(screen.getByRole('link', { name: 'Go to Overview' })).toHaveAttribute('href', '/extensions/ai-grid/overview');
});

const modelReply = (id: string) => (path: string) => {
  if (path === `${consolePrefix}/api/v1/provider-config`) return Response.json({ data: { fakeBackend: true } });
  if (path === `${consolePrefix}/ai_grid.v1.Models/Get`) return Response.json({ object: { id } });
  if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
  if (path === `${consolePrefix}/ai_grid.v1.Models/ListLocations`) return Response.json({ items: [] });
  return unexpectedRequest(path);
};

it.each([
  ['deploy', 'view/deploy'],
  ['view', 'view/view'],
  ['edit', 'view/edit/details'],
  ['Edit', 'view/Edit/details'],
])('loads a direct link to view model %s', async (id, route) => {
  const path = `${modelsUrl}/${route}`;
  setup(path, true, modelReply(id));

  expect(await screen.findByRole('heading', { level: 1, name: id })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(path);
});

it.each([
  ['deploy', 'view/deploy'],
  ['view', 'view/view'],
  ['edit', 'view/edit/details'],
  ['Edit', 'view/Edit/details'],
])('loads a direct link to edit model %s', async (id, details) => {
  const path = `${modelsUrl}/edit/${id}`;
  setup(path, true, modelReply(id));

  expect(await screen.findByRole('heading', { level: 1, name: 'Edit model' })).toBeVisible();
  expect(screen.getByRole('link', { name: id })).toHaveAttribute('href', `${modelsUrl}/${details}`);
  expect(screen.getByLabelText('Current path').textContent).toBe(path);
});

it('opens the edit wizard for model view from its legacy edit bookmark', async () => {
  setup(`${modelsUrl}/view/edit?from=bookmark#edit`, true, modelReply('view'));

  expect(await screen.findByRole('heading', { level: 1, name: 'Edit model' })).toBeVisible();
  expect(screen.getByRole('link', { name: 'view' })).toHaveAttribute('href', `${modelsUrl}/view/view`);
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/edit/view?from=bookmark#edit`);
});

it('opens the creation wizard at the canonical deploy path', async () => {
  setup(`${modelsUrl}/deploy`, true, modelReply('deploy'));

  expect(await screen.findByRole('heading', { level: 1, name: 'Deploy model' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/deploy`);
});

it('keeps a draft in the model wizard when a routing refresh pauses cluster writes', async () => {
  const user = userEvent.setup();
  setup(`${modelsUrl}/deploy`, true, modelReply('deploy'));

  const uri = await screen.findByRole('textbox', { name: 'Model URI' });
  await user.type(uri, 'hf://example/model');
  apiRouting = '{"writesPaused":["clusters"]}';
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  expect(await screen.findByText('Writes are paused for clusters')).toBeVisible();
  expect(screen.getByRole('textbox', { name: 'Model URI' })).toHaveValue('hf://example/model');
});

it.each([
  ['/extensions/ai-grid', '/extensions/ai-grid/overview'],
  [`${modelsUrl}/granite`, `${modelsUrl}/view/granite`],
  [`${modelsUrl}/edit`, `${modelsUrl}/view/edit/details`],
  [`${modelsUrl}/granite/edit`, `${modelsUrl}/edit/granite`],
  [`${modelsUrl}/deploy/edit`, `${modelsUrl}/edit/deploy`],
])('replaces the bookmark %s and preserves its URL suffix', async (legacy, canonical) => {
  const suffix = '?filter=one%20two&filter=three#details';
  setup(`${legacy}${suffix}`, true, (path) => {
    if (path === `${modelsRpc}/Get`) return Response.json({ object: { id: 'granite' } });
    return modelReply('granite')(path);
  });

  await waitFor(() => expect(screen.getByLabelText('Current path').textContent).toBe(`${canonical}${suffix}`));
  await userEvent.click(screen.getByRole('button', { name: 'Browser Back' }));
  expect(await screen.findByRole('heading', { name: 'OSAC clusters' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe('/clusters');
});

it('keeps the invalid coordinates help link inside the AI grid plugin', async () => {
  const cluster = {
    id: 'site-a',
    metadata: { name: 'site-a', labels: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference' } },
    status: { aiGridMember: true, location: { problem: 'Invalid annotation' } },
  };
  setup('/extensions/ai-grid/clusters', true, (path) => {
    if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [cluster] });
    if (path === `${consolePrefix}/ai_grid.v1.Clusters/Get`) return Response.json({ object: cluster });
    return unexpectedRequest(path);
  });

  await userEvent.click(await screen.findByRole('button', { name: 'Actions for site-a' }));
  await userEvent.click(await screen.findByRole('menuitem', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit AI grid cluster' });
  const help = within(dialog).getByRole('link', { name: 'View cluster details' });
  expect(help).toHaveAttribute('href', '/extensions/ai-grid/clusters/site-a');
  await userEvent.click(help);
  await waitFor(() =>
    expect(screen.getByLabelText('Current path')).toHaveTextContent('/extensions/ai-grid/clusters/site-a'),
  );
});

const RaiseWriteResults = () => {
  const { notify } = useNotifications();
  return (
    <button
      onClick={() => {
        [
          'Model saved to Git',
          'Subscription saved to Git',
          'Cluster added',
          'Unable to confirm model deletion',
        ].forEach((title) => notify({ title, variant: 'warning' }));
      }}
    >
      Raise write results
    </button>
  );
};

it('opens notification history from toast overflow and the persistent badge', async () => {
  setup('/extensions/ai-grid/clusters', true, modelReply('deploy'), <RaiseWriteResults />);
  const badge = await screen.findByRole('button', { name: 'AI grid notifications' });
  await userEvent.click(screen.getByRole('button', { name: 'Raise write results' }));
  await userEvent.click(screen.getByRole('button', { name: 'View 1 more notification' }));

  const dialog = screen.getByRole('dialog', { name: 'AI grid notifications' });
  expect(within(dialog).getByText('Model saved to Git')).toBeVisible();
  await userEvent.click(within(dialog).getByRole('button', { name: 'Close notifications' }));
  await waitFor(() => expect(dialog).not.toBeInTheDocument());
  await userEvent.click(badge);
  expect(
    within(screen.getByRole('dialog', { name: 'AI grid notifications' })).getByText('Model saved to Git'),
  ).toBeVisible();
});

const SaveDeployModel = () => {
  const { submitWrite } = useBackgroundWrites();
  return (
    <button
      onClick={() =>
        void submitWrite({ subject: 'model', op: 'create', id: 'deploy', name: 'deploy' }, async () => undefined)
      }
    >
      Save deploy model
    </button>
  );
};

it('links a write notification for the model named deploy to its details', async () => {
  setup('/extensions/ai-grid/clusters', true, modelReply('deploy'), <SaveDeployModel />);
  await screen.findByRole('heading', { level: 1, name: 'Grid clusters' });
  await userEvent.click(screen.getByRole('button', { name: 'Save deploy model' }));

  await userEvent.click(await screen.findByRole('button', { name: 'View model' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'deploy' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/view/deploy?model-api=provider`);
});

it.each([
  ['/models/deploy', 'View model', 'deploy', 'view/deploy', 'deploy'],
  [`${modelsUrl}/widget`, 'View model', 'widget', 'view/widget', 'widget'],
  [`${modelsUrl}/view/widget`, 'Open model', 'widget', 'view/widget', 'widget'],
  [`${modelsUrl}/view/edit`, 'View model', 'edit', 'view/edit/details', 'edit'],
  ['/models/edit', 'View model', 'edit', 'view/edit/details', 'edit'],
  ['/models/view/edit', 'Edit model', 'view', 'edit/view', 'Edit model'],
  [`${modelsUrl}/view/edit`, 'Edit model', 'view', 'edit/view', 'Edit model'],
  [`${modelsUrl}/view/edit/details`, 'View model', 'edit', 'view/edit/details', 'edit'],
])('opens the stored history action %s (%s) after reload', async (to, title, id, route, heading) => {
  sessionStorage.setItem(
    notificationsKey('tester'),
    JSON.stringify([
      {
        id: 'old-write',
        title: 'Model saved to Git',
        variant: 'success',
        timestamp: Date.now(),
        read: true,
        actions: [{ title, to: `${to}?tab=deployment#details` }],
      },
    ]),
  );
  setup('/extensions/ai-grid/clusters', true, modelReply(id));
  await userEvent.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  const history = await screen.findByRole('dialog', { name: 'AI grid notifications' });
  await userEvent.click(within(history).getByRole('button', { name: title }));

  expect(await screen.findByRole('heading', { level: 1, name: heading })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(
    `${modelsUrl}/${route}?tab=deployment&model-api=provider#details`,
  );
});

const subscriptionsUrl = '/extensions/ai-grid/subscriptions';
const subscriptionViewUrl = `${subscriptionsUrl}/view/engineering`;
const engineering = {
  id: 'engineering',
  metadata: { version: 5 },
  spec: {
    owner: { groups: ['engineering'] },
    organization: { id: 'customer-id' },
    modelRefs: [{ name: 'granite', modelId: 'granite', tokenRateLimits: [{ limit: '1000', window: '1h' }] }],
  },
};
const subscriptionReply = (path: string) => {
  if (path === `${consolePrefix}/ai_grid.v1.Models/List`) return Response.json({ items: [{ id: 'granite' }] });
  if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/List`) return Response.json({ items: [engineering] });
  if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/Get`) return Response.json({ object: engineering });
  if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/Update`) return Response.json({ object: engineering });
  if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/Delete`) return Response.json({});
  if (path === `${consolePrefix}/ai_grid.v1.Tenants/List`) {
    return Response.json({ items: [{ id: 'customer-id', metadata: { name: 'Customer account' } }] });
  }
  return unexpectedRequest(path);
};

it.each(['provider', 'fulfillment'])(
  'keeps the subscription model selector closed with mixed sources and %s organizations',
  async (tenants) => {
    apiRouting = JSON.stringify({
      models: 'fulfillment',
      tenants,
      tenantOrganizationIds: { 'tenant-a': 'customer-id' },
    });
    const requests = setup(`${subscriptionsUrl}/create`, true, subscriptionReply);
    expect(await screen.findByRole('heading', { name: 'Page not found' })).toBeVisible();
    expect(requests).not.toContain(`${modelsRpc}/List`);
    expect(requests).not.toContain(`${consolePrefix}/ai_grid.v1.Models/List`);
  },
);

it('does not resolve provider subscription references through the public model catalog', async () => {
  apiRouting = fulfillmentRouting;
  const requests = setup(subscriptionsUrl, true, subscriptionReply);
  expect(await screen.findByRole('link', { name: 'engineering' })).toBeVisible();
  expect(requests).not.toContain(`${modelsRpc}/List`);
  expect(requests).not.toContain(`${consolePrefix}/ai_grid.v1.Models/List`);
});

it.each([
  '/organizations',
  '/clusters',
  '/extensions/ai-grid/subscriptions/view/other',
  '//customer.invalid/engineering',
])('ignores unsupported subscription return destination %s', async (returnTo) => {
  setup({ pathname: `${subscriptionsUrl}/edit/engineering`, state: { returnTo } }, true, subscriptionReply);
  await userEvent.click(await screen.findByRole('button', { name: 'Cancel' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'Subscriptions' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(subscriptionsUrl);
});

it.each([subscriptionsUrl, subscriptionViewUrl])('returns to %s on edit cancel or save', async (origin) => {
  const user = userEvent.setup();
  const url = `${origin}?show=active#engineering`;
  setup(url, true, subscriptionReply);

  const edit = async () => {
    await user.click(await screen.findByRole('button', { name: 'Actions for engineering' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Edit' }));
    await screen.findByRole('heading', { level: 1, name: 'Edit engineering' });
  };

  await edit();
  await user.click(await screen.findByRole('button', { name: 'Cancel' }));
  await waitFor(() => expect(screen.getByLabelText('Current path').textContent).toBe(url));
  await edit();
  await user.type(await screen.findByRole('textbox', { name: 'Description' }), 'Updated description');
  const save = screen.getByRole('button', { name: 'Save changes' });
  expect(save).toBeEnabled();
  await user.click(save);
  await waitFor(() => expect(screen.getByLabelText('Current path').textContent).toBe(url));
  await user.click(await screen.findByRole('button', { name: 'View subscription' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'engineering' })).toBeVisible();

  cleanup();
  setup(subscriptionsUrl, true, subscriptionReply);
  await user.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  const history = await screen.findByRole('dialog', { name: 'AI grid notifications' });
  await user.click(within(history).getByRole('button', { name: 'View subscription' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'engineering' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(`${subscriptionViewUrl}?subscription-api=provider`);
});

it.each(['list', 'details'])('returns to the plugin list after deletion from %s', async (from) => {
  const user = userEvent.setup();
  const url = `${subscriptionsUrl}?show=active#engineering`;
  let removed = false;
  setup(url, true, (path) => {
    if (path === `${consolePrefix}/ai_grid.v1.Subscriptions/Delete`) removed = true;
    if (removed && path === `${consolePrefix}/ai_grid.v1.Subscriptions/List`) return Response.json({ items: [] });
    return subscriptionReply(path);
  });

  if (from === 'details') await user.click(await screen.findByRole('link', { name: 'engineering' }));
  await user.click(await screen.findByRole('button', { name: 'Actions for engineering' }));
  await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));
  const dialog = await screen.findByRole('dialog', { name: 'Delete subscription?' });
  await user.type(within(dialog).getByRole('textbox'), 'engineering');
  await user.click(within(dialog).getByRole('button', { name: 'Delete' }));

  expect(await screen.findByText('No subscriptions')).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(url);
});

it('opens a model’s referencing subscription and shows the customer as plain text', async () => {
  const user = userEvent.setup();
  setup(`${modelsUrl}/view/granite`, true, (path) =>
    path.includes('Subscriptions/') || path.includes('Tenants/')
      ? subscriptionReply(path)
      : modelReply('granite')(path),
  );

  await user.click(await screen.findByRole('button', { name: 'Actions for granite' }));
  await user.click(await screen.findByRole('menuitem', { name: 'Delete' }));
  const dialog = await screen.findByRole('dialog', { name: 'Delete model?' });
  await user.click(await within(dialog).findByRole('link', { name: 'engineering' }));

  expect(await screen.findByText('Customer account', { exact: true })).toBeVisible();
  expect(screen.queryByRole('link', { name: 'Customer account' })).not.toBeInTheDocument();
  expect(screen.getByLabelText('Current path').textContent).toBe(subscriptionViewUrl);
});

it('does not follow a stored public model action to a provider model with the same ID', async () => {
  apiRouting = undefined;
  window.sessionStorage.setItem(
    notificationsKey('tester'),
    JSON.stringify([
      {
        id: 'public-widget',
        title: 'Model Widget is ready',
        variant: 'success',
        timestamp: Date.now(),
        read: false,
        actions: [{ title: 'View model', to: '/extensions/ai-grid/models/view/widget?model-api=fulfillment' }],
      },
    ]),
  );
  const requests = setup('/extensions/ai-grid/clusters', true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    return unexpectedRequest(path);
  });
  await userEvent.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  await userEvent.click(await screen.findByRole('button', { name: 'View model' }));
  expect(await screen.findByRole('heading', { name: 'This model link uses a different API' })).toBeVisible();
  expect(requests.some((path) => path.endsWith('Models/Get'))).toBe(false);
});

it('keeps a stored provider model action pinned through a switch to Fulfillment', async () => {
  const user = userEvent.setup();
  let routing = '{}';
  window.sessionStorage.setItem(
    notificationsKey('tester'),
    JSON.stringify([
      {
        id: 'provider-widget',
        title: 'Model Widget is ready',
        variant: 'success',
        timestamp: Date.now(),
        read: false,
        actions: [{ title: 'View model', to: `${modelsUrl}/widget?tab=details#deployment` }],
      },
    ]),
  );
  const requests = setup(
    '/extensions/ai-grid/clusters',
    true,
    (path) => {
      if (path === configPath) return Response.json({ data: { apiRouting: routing } });
      if (path === clustersList) return Response.json({ items: [] });
      if (path === `${consolePrefix}/ai_grid.v1.Models/Get`) return Response.json({ object: { id: 'widget' } });
      return unexpectedRequest(path);
    },
    undefined,
    true,
  );

  await user.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  await user.click(await screen.findByRole('button', { name: 'View model' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'widget' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(
    `${modelsUrl}/view/widget?tab=details&model-api=provider#deployment`,
  );

  routing = fulfillmentRouting;
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  expect(await screen.findByRole('heading', { name: 'This model link uses a different API' })).toBeVisible();
  expect(requests).not.toContain(`${modelsRpc}/Get`);
});

it('keeps an open public model notification pinned through rollback and reload', async () => {
  const user = userEvent.setup();
  const providerGet = `${consolePrefix}/ai_grid.v1.Models/Get`;
  apiRouting = fulfillmentRouting;
  window.sessionStorage.setItem(
    notificationsKey('tester'),
    JSON.stringify([
      {
        id: 'public-widget',
        title: 'Model Widget is ready',
        variant: 'success',
        timestamp: Date.now(),
        read: false,
        actions: [{ title: 'View model', to: `${modelsUrl}/view/widget?model-api=fulfillment` }],
      },
    ]),
  );
  const reply = (path: string) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${modelsRpc}/Get`) return Response.json({ object: { id: 'widget' } });
    if (path === providerGet) {
      return Response.json({
        object: { id: 'widget', metadata: { annotations: { 'openshift.io/display-name': 'Provider widget' } } },
      });
    }
    return unexpectedRequest(path);
  };
  const requests = setup('/extensions/ai-grid/clusters', true, reply);
  await user.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  await user.click(await screen.findByRole('button', { name: 'View model' }));
  expect(await screen.findByRole('heading', { name: 'widget', level: 1 })).toBeVisible();
  expect(requests).toContain(`${modelsRpc}/Get`);

  apiRouting = undefined;
  focusManager.setFocused(false);
  focusManager.setFocused(true);
  const title = 'This model link uses a different API';
  expect(await screen.findByRole('heading', { name: title })).toBeVisible();
  expect(requests).not.toContain(providerGet);

  const openUrl = screen.getByLabelText('Current path').textContent ?? '';
  cleanup();
  const afterReload = setup(openUrl, true, reply);
  expect(await screen.findByRole('heading', { name: title })).toBeVisible();
  expect(afterReload).not.toContain(providerGet);
});

it('lists registered spokes by Fulfillment ID and opens the matching details', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const rpc = '/api/fulfillment/osac.private.v1.WorkloadClusters';
  const spoke = {
    id: 'spoke-123',
    spec: {
      clusterTypes: ['CLUSTER_TYPE_MAAS_SPOKE'],
      maasSpokeConfig: { maasHub: { id: 'hub-a' }, managedCluster: { name: 'registered-cluster' } },
    },
    status: { maasSpokeStatus: { managedCluster: { capacity: { cpu: '8' } } } },
  };
  const requests = setup('/extensions/ai-grid/clusters', true, async (path, init, search) => {
    if (path === `${rpc}/List`) {
      expect(new Headers(init?.headers).get('connect-timeout-ms')).toBe('30000');
      expect(JSON.parse(search?.get('message') ?? (await new Response(init?.body).text()))).toEqual({
        offset: 0,
        limit: 100,
        filter: '2 in this.spec.cluster_types',
      });
      return Response.json({ items: [spoke] });
    }
    if (path === `${rpc}/Get`) {
      expect(JSON.parse(search?.get('message') ?? (await new Response(init?.body).text()))).toEqual({
        id: 'spoke-123',
      });
      return Response.json({ object: spoke });
    }
    return unexpectedRequest(path);
  });

  expect(await screen.findByText(/Use the provider cluster source for first enrollment/)).toBeVisible();
  const link = await screen.findByRole('link', { name: 'registered-cluster' });
  expect(within(link.closest('tr')!).getByText('No GPUs')).toBeVisible();
  expect(link).toHaveAttribute('href', '/extensions/ai-grid/clusters/spoke-123?clusterSource=fulfillment');
  await userEvent.click(link);
  expect(await screen.findByRole('heading', { name: 'registered-cluster' })).toBeVisible();
  expect(requests).not.toContain(clustersList);
});

const workloadRpc = '/api/fulfillment/osac.private.v1.WorkloadClusters';
const gridClustersUrl = '/extensions/ai-grid/clusters';
const spokeFixture = (id: string, name: string, hub: string, location = 'desired-east') => ({
  id,
  metadata: { version: 7 },
  spec: {
    clusterTypes: ['CLUSTER_TYPE_MAAS_SPOKE'],
    maasSpokeConfig: {
      maasHub: { id: hub },
      managedCluster: {
        name,
        labels: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference', 'ai-grid/team': 'blue', location },
      },
    },
  },
  status: {
    conditions: [
      {
        type: 'LabelsReconciled',
        status: 'True',
        reason: 'LabelsApplied',
        message: '',
        lastTransitionTime: '2026-12-18T18:00:00Z',
      },
    ],
    maasSpokeStatus: {
      managedCluster: {
        aiGridMember: true,
        state: 'MANAGED_CLUSTER_STATE_READY',
        role: 'inference',
        locationLabel: 'observed-west',
        provisioning: 'Compliant',
        location: { siteName: 'West site', region: 'west-1', source: 'ANNOTATIONS', latitude: 0, longitude: 1 },
      },
    },
  },
});

it('keeps copied registration links scoped to Fulfillment after deletion and rollback', async () => {
  const url = `${gridClustersUrl}/deleted-id?clusterSource=fulfillment`;
  apiRouting = '{"clusters":"fulfillment"}';
  const fulfillmentRequests = setup(url, true, (path) => {
    if (path === `${workloadRpc}/Get`) return Response.json({ code: 'not_found' }, { status: 404 });
    return unexpectedRequest(path);
  });
  expect(await screen.findByText('Cluster not found')).toBeVisible();
  expect(fulfillmentRequests).toEqual([`${workloadRpc}/Get`]);

  cleanup();
  apiRouting = '{"clusters":"provider"}';
  const providerRequests = setup(url, true, unexpectedRequest);
  expect(await screen.findByText('Fulfillment cluster source is inactive')).toBeVisible();
  expect(providerRequests).toEqual([]);
});

it('shows an unreachable hub instead of the last ready health and preserves observed location', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const spoke = spokeFixture('id-a', 'registered', 'hub-a');
  spoke.status.conditions.push({
    type: 'Unreachable',
    status: 'True',
    reason: 'MaaSHubUnreachable',
    message: 'The MaaS hub is unreachable.',
    lastTransitionTime: '2026-12-18T19:00:00Z',
  });
  setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, (path) => {
    if (path === `${workloadRpc}/Get`) return Response.json({ object: spoke });
    return unexpectedRequest(path);
  });

  expect(await screen.findByText('Unknown', { exact: true })).toBeVisible();
  expect(screen.getByText('observed-west')).toBeVisible();
  expect(screen.queryByText('Ready', { exact: true })).not.toBeInTheDocument();
});

it('disambiguates registrations with the same ACM name and keeps unambiguous legacy links', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const items = [spokeFixture('id-a', 'shared', 'hub-a'), spokeFixture('id-b', 'shared', 'hub-b')];
  setup(gridClustersUrl, true, (path) => {
    if (path === `${workloadRpc}/List`) return Response.json({ items });
    return unexpectedRequest(path);
  });

  const links = await screen.findAllByRole('link', { name: 'shared' });
  expect(links.map((link) => link.getAttribute('href'))).toEqual([
    `${gridClustersUrl}/id-a?clusterSource=fulfillment`,
    `${gridClustersUrl}/id-b?clusterSource=fulfillment`,
  ]);
  expect(screen.getByText('Hub: hub-a')).toBeVisible();
  expect(screen.getByText('Hub: hub-b')).toBeVisible();

  cleanup();
  const requests = setup(`${gridClustersUrl}/shared`, true, (path) => {
    if (path === `${workloadRpc}/Get`) return Response.json({ code: 'not_found' }, { status: 404 });
    if (path === `${workloadRpc}/List`) return Response.json({ items });
    return unexpectedRequest(path);
  });
  expect(await screen.findByText(/matches more than one hub/)).toBeVisible();
  expect(requests).toEqual([`${workloadRpc}/List`]);

  cleanup();
  items.pop();
  setup(`${gridClustersUrl}/shared`, true, async (path, init, search) => {
    if (path === `${workloadRpc}/List`) return Response.json({ items });
    if (path === `${workloadRpc}/Get`) {
      const body = JSON.parse(search?.get('message') ?? (await new Response(init?.body).text()));
      return body.id === 'id-a'
        ? Response.json({ object: items[0] })
        : Response.json({ code: 'not_found' }, { status: 404 });
    }
    return unexpectedRequest(path);
  });
  expect(await screen.findByRole('heading', { level: 1, name: 'shared' })).toBeVisible();
  expect(screen.getByText('hub-a')).toBeVisible();
});

it('resolves a legacy name before an unrelated registration ID that matches it', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const matchingName = spokeFixture('id-a', 'shared', 'hub-a');
  const matchingId = spokeFixture('shared', 'different-name', 'hub-b');
  const requests = setup(`${gridClustersUrl}/shared`, true, async (path, init, search) => {
    if (path === `${workloadRpc}/List`) return Response.json({ items: [matchingName, matchingId] });
    if (path === `${workloadRpc}/Get`) {
      const { id } = JSON.parse(search?.get('message') ?? (await new Response(init?.body).text()));
      return Response.json({ object: id === 'shared' ? matchingId : matchingName });
    }
    return unexpectedRequest(path);
  });

  expect(await screen.findByRole('heading', { name: 'shared', level: 1 })).toBeVisible();
  expect(requests[0]).toBe(`${workloadRpc}/List`);
  expect(screen.getByLabelText('Current path')).toHaveTextContent(`${gridClustersUrl}/id-a?clusterSource=fulfillment`);
});

it.each([
  { items: ['id-a', 'id-b'], error: /matches more than one hub/ },
  { items: [], error: 'Cluster not found' },
  { items: ['id-b'], error: /now points to a different registration/ },
])('hides cached legacy details when inventory refresh returns $items', async ({ items, error }) => {
  apiRouting = '{"clusters":"fulfillment"}';
  const first = spokeFixture('id-a', 'shared', 'hub-a');
  const second = spokeFixture('id-b', 'shared', 'hub-b');
  const legacy = `${gridClustersUrl}/shared?tab=overview#details`;
  const refreshedList = deferred<Response>();
  let readCachedLink = false;
  const OpenLegacyLink = () => {
    const navigate = useNavigate();
    return <button onClick={() => navigate(legacy)}>Open legacy link</button>;
  };
  setup(
    legacy,
    true,
    async (path, init, search) => {
      if (path === `${workloadRpc}/List`) {
        return readCachedLink ? refreshedList.promise : Response.json({ items: [first] });
      }
      if (path === `${workloadRpc}/Get`) {
        const body = JSON.parse(search?.get('message') ?? (await new Response(init?.body).text()));
        return body.id === 'id-a'
          ? Response.json({ object: first })
          : Response.json({ code: 'not_found' }, { status: 404 });
      }
      return unexpectedRequest(path);
    },
    <OpenLegacyLink />,
  );

  const openLegacyLink = screen.getByRole('button', { name: 'Open legacy link' });
  const action = await screen.findByRole('button', { name: 'Actions for shared' });
  expect(screen.getByLabelText('Current path')).toHaveTextContent(
    `${gridClustersUrl}/id-a?tab=overview&clusterSource=fulfillment#details`,
  );
  await userEvent.click(action);
  await userEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
  expect(await screen.findByRole('dialog', { name: 'Edit AI grid cluster' })).toBeVisible();

  readCachedLink = true;
  await userEvent.click(openLegacyLink);
  expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
  expect(screen.queryByRole('button', { name: 'Actions for shared' })).not.toBeInTheDocument();
  expect(screen.queryByText('hub-a')).not.toBeInTheDocument();

  refreshedList.resolve(
    Response.json({ items: [first, second].filter((spoke) => items.some((id) => id === spoke.id)) }),
  );
  expect(await screen.findByText(error)).toBeVisible();
  expect(screen.getByLabelText('Current path')).toHaveTextContent(legacy);
  expect(screen.queryByRole('button', { name: 'Actions for shared' })).not.toBeInTheDocument();
});

it('keeps first enrollment available on the default provider source', async () => {
  const cluster = { id: 'provider-candidate', status: { state: 'MANAGED_CLUSTER_STATE_READY', aiGridMember: false } };
  const requests = setup(gridClustersUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [cluster] });
    return unexpectedRequest(path);
  });
  const row = (await screen.findByRole('link', { name: cluster.id })).closest('tr');
  if (!row) throw new Error('Provider candidate row is missing.');
  const add = within(row).getByRole('button', { name: 'Add provider-candidate to AI grid' });
  expect(add).not.toHaveAttribute('aria-disabled', 'true');
  await userEvent.click(add);
  expect(await screen.findByRole('dialog', { name: 'Add cluster to AI grid' })).toBeVisible();
  expect(requests).toEqual([clustersList]);
});

it('locks desired-label updates, reloads a conflict, and shows pending and failed reconciliation across reloads', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const user = userEvent.setup();
  const spoke = spokeFixture('id-a', 'registered', 'hub-a');
  const labels = spoke.spec.maasSpokeConfig.managedCluster.labels;
  spoke.status.maasSpokeStatus.managedCluster.provisioning = 'Pending';
  const since = Date.now();
  window.sessionStorage.setItem(
    watchesKey('tester'),
    JSON.stringify([
      {
        key: 'pending-spoke',
        id: 'id-a',
        name: 'registered',
        subject: 'cluster',
        op: 'update',
        origin: 'fulfillment',
        stage: 'ready',
        since,
        role: 'inference',
        expected: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference', location: labels.location },
      },
    ]),
  );
  let writes = 0;
  let rejectReads = false;
  let failedReads = 0;
  const reply = async (path: string, init?: RequestInit) => {
    if (path === `${workloadRpc}/Get`) {
      if (rejectReads) {
        failedReads++;
        return Response.json({ code: 'unavailable' }, { status: 503 });
      }
      return Response.json({ object: spoke });
    }
    if (path === `${workloadRpc}/Update`) {
      writes++;
      const body = JSON.parse(await new Response(init?.body).text());
      expect(body).toEqual({
        object: {
          id: 'id-a',
          metadata: { version: writes === 1 ? 7 : 8 },
          spec: { maasSpokeConfig: { managedCluster: { labels: { ...labels, location: 'new-location' } } } },
        },
        updateMask: 'spec.maasSpokeConfig.managedCluster.labels',
        lock: true,
      });
      if (writes === 1) {
        labels['ai-grid/team'] = 'red';
        spoke.metadata.version = 8;
        return Response.json({ code: 'aborted', message: 'stale version' }, { status: 409 });
      }
      labels.location = 'new-location';
      spoke.metadata.version = 9;
      rejectReads = true;
      spoke.status.conditions = [
        {
          type: 'LabelsReconciled',
          status: 'Unknown',
          reason: 'ObservationPending',
          message: '',
          lastTransitionTime: '2026-12-18T18:05:00Z',
        },
      ];
      return Response.json({ object: spoke });
    }
    return unexpectedRequest(path);
  };
  setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, reply);

  expect(await screen.findByText('observed-west')).toBeVisible();
  expect(screen.getByText('Capacity is not reported for this cluster.')).toBeVisible();
  await user.click(screen.getByRole('button', { name: 'Actions for registered' }));
  expect(screen.queryByRole('menuitem', { name: 'Remove from AI grid' })).not.toBeInTheDocument();
  await user.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit AI grid cluster' });
  const location = within(dialog).getByRole('textbox', { name: 'Location label' });
  expect(location).toHaveValue('desired-east');
  await user.clear(location);
  await user.type(location, 'new-location');
  const save = within(dialog).getByRole('button', { name: 'Save' });
  await user.click(save);
  expect(await within(dialog).findByText(/latest version is now shown/)).toBeVisible();
  await user.click(save);
  expect(await screen.findByText('Changes to cluster registered accepted')).toBeVisible();
  expect(screen.getByText('Waiting for the hub to confirm the requested cluster settings')).toBeVisible();
  expect(screen.getByText('observed-west')).toBeVisible();
  expect(writes).toBe(2);
  expect(JSON.parse(window.sessionStorage.getItem(watchesKey('tester')) ?? '[]')).toEqual([
    expect.objectContaining({
      since,
      reconciliationSince: expect.any(Number),
      role: 'inference',
      expected: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference', location: 'new-location' },
    }),
  ]);

  await waitFor(() => expect(failedReads).toBeGreaterThan(0));
  rejectReads = false;
  spoke.metadata.version++;
  spoke.status.maasSpokeStatus.managedCluster.locationLabel = 'new-location';
  spoke.status.conditions[0].status = 'True';
  act(() => {
    focusManager.setFocused(false);
    focusManager.setFocused(true);
  });
  expect(await screen.findByText('The hub applied the requested cluster settings')).toBeVisible();
  expect(screen.queryByText('observed-west')).not.toBeInTheDocument();

  cleanup();
  spoke.status.conditions = [
    {
      type: 'LabelsReconciled',
      status: 'False',
      reason: 'ManagedClusterPatchFailed',
      message: 'Hub refused the label patch.',
      lastTransitionTime: '2026-12-18T18:06:00Z',
    },
  ];
  setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, reply);
  expect(await screen.findByText('Unable to apply requested cluster settings')).toBeVisible();
  expect(
    within(
      screen.getByText('Unable to apply requested cluster settings').closest('.pf-v6-c-alert') as HTMLElement,
    ).getByText('Hub refused the label patch.'),
  ).toBeVisible();
  expect(writes).toBe(2);
});

it('uses the requested location when re-enrolling after a conflicting edit', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const user = userEvent.setup();
  const spoke = spokeFixture('id-a', 'registered', 'hub-a');
  const labels = spoke.spec.maasSpokeConfig.managedCluster.labels;
  labels['ai-grid/enabled'] = 'false';
  spoke.status.maasSpokeStatus.managedCluster.aiGridMember = false;
  let writes = 0;
  setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, async (path, init) => {
    if (path === `${workloadRpc}/Get`) return Response.json({ object: spoke });
    if (path === `${workloadRpc}/Update`) {
      const { object } = JSON.parse(await new Response(init?.body).text());
      expect(object.spec.maasSpokeConfig.managedCluster.labels.location).toBe(labels.location);
      expect(object.metadata.version).toBe(spoke.metadata.version);
      if (++writes === 1) {
        labels.location = 'another-requested-location';
        spoke.metadata.version++;
        return Response.json({ code: 'aborted', message: 'stale version' }, { status: 409 });
      }
      labels['ai-grid/enabled'] = 'true';
      spoke.metadata.version++;
      return Response.json({ object: spoke });
    }
    return unexpectedRequest(path);
  });

  await user.click(await screen.findByRole('button', { name: 'Add to AI grid' }));
  const dialog = await screen.findByRole('dialog', { name: 'Add cluster to AI grid' });
  const location = within(dialog).getByRole('textbox', { name: 'Location label' });
  expect(location).toHaveValue('desired-east');
  const add = within(dialog).getByRole('button', { name: 'Add' });
  await user.click(add);
  expect(await within(dialog).findByText(/Their values are now shown/)).toBeVisible();
  expect(location).toHaveValue('another-requested-location');
  await user.click(add);
  await waitFor(() => expect(dialog).not.toBeInTheDocument());
  expect(writes).toBe(2);
  expect(JSON.parse(window.sessionStorage.getItem(watchesKey('tester')) ?? '[]')).toEqual([
    expect.objectContaining({ op: 'add', origin: 'fulfillment', stage: 'ready' }),
  ]);
});

it('dismisses an open edit when refreshing a deleted registration', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const spoke = spokeFixture('id-a', 'registered', 'hub-a');
  let deleted = false;
  const requests = setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, (path) => {
    if (path === `${workloadRpc}/Get`) {
      return deleted ? Response.json({ code: 'not_found' }, { status: 404 }) : Response.json({ object: spoke });
    }
    return unexpectedRequest(path);
  });
  await userEvent.click(await screen.findByRole('button', { name: 'Actions for registered' }));
  await userEvent.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit AI grid cluster' });
  deleted = true;
  act(() => focusManager.setFocused(true));

  expect(await screen.findByText('Cluster not found')).toBeVisible();
  expect(dialog).not.toBeInTheDocument();
  expect(screen.queryByTestId('cluster-actions')).not.toBeInTheDocument();
  expect(requests).toEqual([`${workloadRpc}/Get`, `${workloadRpc}/Get`]);
});

it('resumes a Fulfillment provisioning watch at its origin after switching the pages to provider', async () => {
  window.sessionStorage.setItem(
    watchesKey('tester'),
    JSON.stringify([
      {
        key: 'pending-spoke',
        id: 'id-a',
        name: 'registered',
        subject: 'cluster',
        op: 'add',
        origin: 'fulfillment',
        stage: 'ready',
        since: Date.now(),
        role: 'inference',
        expected: { 'ai-grid/enabled': 'true', 'ai-grid/role': 'inference' },
      },
    ]),
  );
  const requests = setup(gridClustersUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${workloadRpc}/Get`) return Response.json({ object: spokeFixture('id-a', 'registered', 'hub-a') });
    return unexpectedRequest(path);
  });
  expect(await screen.findByText('Cluster registered is provisioned')).toBeVisible();
  expect(requests.sort()).toEqual([clustersList, `${workloadRpc}/Get`].sort());
});

it('clears Fulfillment inventory when the session expires', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  let expired = false;
  const requests = setup(
    gridClustersUrl,
    true,
    (path) => {
      if (path === `${workloadRpc}/List`)
        return expired
          ? Response.json({ code: 'unauthenticated' }, { status: 401 })
          : Response.json({ items: [spokeFixture('id-a', 'registered', 'hub-a')] });
      return unexpectedRequest(path);
    },
    undefined,
    false,
    () =>
      expired
        ? Response.json({ error: 'Session expired' }, { status: 401 })
        : Response.json({ data: { username: 'tester', groups: [], isProviderAdmin: true } }),
  );
  expect(await screen.findByRole('link', { name: 'registered' })).toBeVisible();
  expired = true;
  await userEvent.click(screen.getByRole('button', { name: 'Refresh' }));
  expect(await screen.findByRole('heading', { name: 'Session expired' })).toBeVisible();
  expect(screen.queryByRole('link', { name: 'registered' })).not.toBeInTheDocument();
  expect(requests).not.toContain(clustersList);
});

it('does not read Fulfillment cluster registrations for a tenant user', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const requests = setup(gridClustersUrl, false, unexpectedRequest);
  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests).toEqual([]);
});

it('verifies an unanswered label update through Fulfillment after rolling back to provider', async () => {
  apiRouting = '{"clusters":"fulfillment"}';
  const spoke = spokeFixture('id-a', 'registered', 'hub-a');
  const user = userEvent.setup();
  const before = setup(`${gridClustersUrl}/id-a?clusterSource=fulfillment`, true, (path, init) => {
    if (path === `${workloadRpc}/Get`) return Response.json({ object: spoke });
    if (path === `${workloadRpc}/Update`) {
      expect(new Headers(init?.headers).get('connect-timeout-ms')).toBe('30000');
      expect(JSON.parse(window.sessionStorage.getItem(watchesKey('tester')) ?? '[]')).toEqual([
        expect.objectContaining({ origin: 'fulfillment', stage: 'sent', id: 'id-a', version: 7 }),
      ]);
      return Response.json({ code: 'deadline_exceeded' }, { status: 504 });
    }
    return unexpectedRequest(path);
  });
  await user.click(await screen.findByRole('button', { name: 'Actions for registered' }));
  await user.click(screen.getByRole('menuitem', { name: 'Edit' }));
  const dialog = await screen.findByRole('dialog', { name: 'Edit AI grid cluster' });
  const location = within(dialog).getByRole('textbox', { name: 'Location label' });
  await user.clear(location);
  await user.type(location, 'new-location');
  await user.click(within(dialog).getByRole('button', { name: 'Save' }));
  expect(await screen.findByText('Waiting for Fulfillment to confirm changes to cluster registered')).toBeVisible();
  expect(before.filter((request) => request.endsWith('/Update'))).toEqual([`${workloadRpc}/Update`]);

  cleanup();
  apiRouting = undefined;
  spoke.metadata.version = 8;
  spoke.spec.maasSpokeConfig.managedCluster.labels.location = 'new-location';
  spoke.status.maasSpokeStatus.managedCluster.locationLabel = 'new-location';
  const after = setup(gridClustersUrl, true, (path) => {
    if (path === clustersList) return Response.json({ items: [] });
    if (path === `${workloadRpc}/Get`) return Response.json({ object: spoke });
    return unexpectedRequest(path);
  });
  expect(await screen.findByText('Cluster registered labels reconciled')).toBeVisible();
  await waitFor(() => expect(after).toContain(clustersList));
  expect(after).toContain(`${workloadRpc}/Get`);
  expect(after.every((request) => !request.endsWith('/Update'))).toBe(true);
});
