import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { type InitialEntry, MemoryRouter, Route, Routes, useLocation, useNavigate } from 'react-router-dom';

import { notificationsKey } from '../notifications/storageKeys';
import { useBackgroundWrites } from '../notifications/useBackgroundWrites';
import { useNotifications } from '../notifications/useNotifications';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';

const modelsUrl = '/extensions/ai-grid/models';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';

const consolePrefix = '/api/plugin/ai-grid-provider-console';
const userPath = `${consolePrefix}/api/v1/user`;

const setup = (
  path: InitialEntry,
  isProviderAdmin: boolean,
  reply: (path: string) => Response,
  children?: React.ReactNode,
) => {
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (url: string) => {
    const requestPath = new URL(url, window.location.origin).pathname;
    if (requestPath === userPath) {
      return Response.json({ data: { username: 'tester', groups: [], isProviderAdmin } });
    }
    requests.push(requestPath);
    return reply(requestPath);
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', '1');
});

afterEach(() => {
  cleanup();
  sessionStorage.removeItem(notificationsKey('tester'));
  vi.unstubAllEnvs();
  vi.unstubAllGlobals();
});

it('uses the OSAC proxy to list and get models for a provider admin', async () => {
  const model = { id: 'draft-model', spec: { sourceUri: 'hf://example/model', servingProfile: 'default' } };
  const requests = setup(modelsUrl, true, (path) => {
    if (path === `${modelsRpc}/List`) return Response.json({ items: [model] });
    if (path === `${modelsRpc}/Get`) return Response.json({ object: model });
    return unexpectedRequest(path);
  });

  const modelLink = await screen.findByRole('link', { name: 'draft-model' });
  expect(modelLink).toHaveAttribute('href', `${modelsUrl}/view/draft-model`);
  expect(screen.queryByRole('link', { name: 'Deploy model' })).toBeNull();
  await userEvent.click(modelLink);
  expect(await screen.findByText('hf://example/model')).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Actions' })).toBeNull();
  expect(requests).toEqual([`${modelsRpc}/List`, `${modelsRpc}/Get`]);
});

it('uses the existing AI Grid Models API by default', async () => {
  const listPath = `${consolePrefix}/ai_grid.v1.Models/List`;
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
  const requests = setup(modelsUrl, true, (path) => {
    if (path === listPath) return Response.json({ items: [{ id: 'fake-model' }] });
    if (path === `${consolePrefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
    if (path === `${consolePrefix}/api/v1/config`) return Response.json({ data: { fakeBackend: true } });
    return unexpectedRequest(path);
  });

  expect(await screen.findByRole('link', { name: 'fake-model' })).toBeVisible();
  expect(requests).toContain(listPath);
  expect(requests).not.toContain(`${modelsRpc}/List`);
});

it('shows Fulfillment permission denial without falling back to AI Grid Models', async () => {
  const requests = setup(modelsUrl, true, (path) => {
    if (path === `${modelsRpc}/List`) {
      return Response.json({ code: 'permission_denied', message: 'Cloud Provider Admin required' }, { status: 403 });
    }
    return unexpectedRequest(path);
  });

  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests).toEqual([`${modelsRpc}/List`]);
});

it('denies a tenant user before any Models request', async () => {
  const requests = setup(modelsUrl, false, unexpectedRequest);

  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests).toEqual([]);
});

it.each(['/extensions/ai-grid/organizations', `${modelsUrl}/deploy`, `${modelsUrl}/edit/draft-model`])(
  'shows not found at %s without redirecting or making a Models request',
  async (path) => {
    const requests = setup(path, true, unexpectedRequest);

    expect(await screen.findByText('Page not found')).toBeVisible();
    expect(screen.getByLabelText('Current path')).toHaveTextContent(path);
    expect(requests).toEqual([]);
    expect(screen.getByRole('link', { name: 'Go to Overview' })).toHaveAttribute(
      'href',
      '/extensions/ai-grid/overview',
    );
  },
);

const modelReply = (id: string) => (path: string) => {
  if (path === `${consolePrefix}/api/v1/config`) return Response.json({ data: { fakeBackend: true } });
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
  const path = `${modelsUrl}/edit/${id}`;
  setup(path, true, modelReply(id));

  expect(await screen.findByRole('heading', { level: 1, name: 'Edit model' })).toBeVisible();
  expect(screen.getByRole('link', { name: id })).toHaveAttribute('href', `${modelsUrl}/${details}`);
  expect(screen.getByLabelText('Current path').textContent).toBe(path);
});

it('opens the edit wizard for model view from its legacy edit bookmark', async () => {
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
  setup(`${modelsUrl}/view/edit?from=bookmark#edit`, true, modelReply('view'));

  expect(await screen.findByRole('heading', { level: 1, name: 'Edit model' })).toBeVisible();
  expect(screen.getByRole('link', { name: 'view' })).toHaveAttribute('href', `${modelsUrl}/view/view`);
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/edit/view?from=bookmark#edit`);
});

it('opens the creation wizard at the canonical deploy path', async () => {
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
  setup(`${modelsUrl}/deploy`, true, modelReply('deploy'));

  expect(await screen.findByRole('heading', { level: 1, name: 'Deploy model' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/deploy`);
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
  setup('/extensions/ai-grid/clusters', true, modelReply('deploy'), <SaveDeployModel />);
  await screen.findByRole('heading', { level: 1, name: 'Grid clusters' });
  await userEvent.click(screen.getByRole('button', { name: 'Save deploy model' }));

  await userEvent.click(await screen.findByRole('button', { name: 'View model' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'deploy' })).toBeVisible();
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/view/deploy`);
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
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
  expect(screen.getByLabelText('Current path').textContent).toBe(`${modelsUrl}/${route}?tab=deployment#details`);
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
  expect(screen.getByLabelText('Current path').textContent).toBe(subscriptionViewUrl);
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
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', undefined);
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
