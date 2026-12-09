import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';

import { useNotifications } from '../notifications/useNotifications';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';

const modelsUrl = '/extensions/ai-grid/models';
const modelsRpc = '/api/fulfillment/osac.public.v1.Models';

const consolePrefix = '/api/plugin/ai-grid-provider-console';
const userPath = `${consolePrefix}/api/v1/user`;

const setup = (
  path: string,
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
    <MemoryRouter initialEntries={[path]}>
      <AIGridContextProvider>
        <CurrentLocation />
        {children}
        <Routes>
          <Route path="/extensions/ai-grid/*" element={<AIGridRoutes />} />
        </Routes>
      </AIGridContextProvider>
    </MemoryRouter>,
  );
  return requests;
};

const CurrentLocation = () => <output aria-label="Current path">{useLocation().pathname}</output>;
const unexpectedRequest = (path: string): never => {
  throw new Error(`Unexpected request to ${path}`);
};

beforeEach(() => {
  vi.stubEnv('VITE_AI_GRID_FULFILLMENT_MODELS', '1');
});

afterEach(() => {
  cleanup();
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

it.each(['/extensions/ai-grid/organizations', `${modelsUrl}/deploy`, `${modelsUrl}/draft-model/edit`])(
  'shows not found at %s without redirecting or making a Models request',
  async (path) => {
    const requests = setup(path, true, unexpectedRequest);

    expect(await screen.findByText('Page not found')).toBeVisible();
    expect(screen.getByLabelText('Current path')).toHaveTextContent(path);
    expect(requests).toEqual([]);
  },
);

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
  setup('/extensions/ai-grid/organizations', true, unexpectedRequest, <RaiseWriteResults />);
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
