import { cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';

const prefix = '/api/plugin/ai-grid-provider-console';
const tenantRpc = '/api/fulfillment/osac.public.v1.Tenants';
const subscriptionPath = '/extensions/ai-grid/subscriptions';
const routing = {
  tenants: 'fulfillment',
  tenantOrganizationIds: { 'tenant-a': 'org-a', 'tenant-b': 'org-b' },
};
const tenantA = { id: 'tenant-a', metadata: { name: 'customer' } };
const tenantB = { id: 'tenant-b', metadata: { name: 'customer' } };

const setup = (
  pathname: string,
  tenantReply: (url: URL, request?: RequestInit) => Response | Promise<Response>,
  organization = 'org-a',
) => {
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (url: string, request?: RequestInit) => {
    const parsed = new URL(url, window.location.origin);
    requests.push(parsed.pathname);
    if (parsed.pathname === `${prefix}/api/v1/user`) {
      return Response.json({ data: { username: 'test-admin', groups: [], isProviderAdmin: true } });
    }
    if (parsed.pathname === `${prefix}/api/v1/provider-config`) {
      return Response.json({ data: { fakeBackend: true, apiRouting: JSON.stringify(routing) } });
    }
    if (parsed.pathname === `${prefix}/ai_grid.v1.Models/List`) return Response.json({ items: [] });
    if (parsed.pathname === `${prefix}/ai_grid.v1.Subscriptions/Get`) {
      return Response.json({ object: { id: 'subscription', spec: { organization: { id: organization } } } });
    }
    if (parsed.pathname.startsWith(tenantRpc)) return tenantReply(parsed, request);
    throw new Error(`Unexpected request to ${parsed.pathname}`);
  });
  render(
    <MemoryRouter initialEntries={[pathname]}>
      <AIGridContextProvider>
        <Routes>
          <Route path="/extensions/ai-grid/*" element={<AIGridRoutes />} />
        </Routes>
      </AIGridContextProvider>
    </MemoryRouter>,
  );
  return requests;
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

it('lists all mapped OSAC tenants and distinguishes equal display names by tenant ID', async () => {
  const offsets: number[] = [];
  const requests = setup(`${subscriptionPath}/create`, async (url, request) => {
    expect(url.pathname).toBe(`${tenantRpc}/List`);
    const { offset } = JSON.parse(url.searchParams.get('message') ?? (await new Response(request?.body).text())) as {
      offset: number;
    };
    offsets.push(offset);
    return Response.json({ size: 1, total: 2, items: [offset === 0 ? tenantA : tenantB] });
  });
  const organization = await screen.findByRole('combobox', { name: 'Organization' });
  await waitFor(() => expect(organization).toBeEnabled());
  await userEvent.click(organization);
  expect(await screen.findByRole('option', { name: 'customer (tenant-a)' })).toBeVisible();
  expect(screen.getByRole('option', { name: 'customer (tenant-b)' })).toBeVisible();
  expect(offsets).toEqual([0, 1]);
  expect(requests).not.toContain(`${prefix}/ai_grid.v1.Tenants/List`);
});

const listTenants = () => Response.json({ size: 1, total: 1, items: [tenantA] });
const forbidden = () =>
  Response.json({ code: 'permission_denied', message: 'Tenant access is denied' }, { status: 403 });

it('links a mapped organization only after Get returns the authorized tenant ID', async () => {
  setup(`${subscriptionPath}/view/subscription`, async (url, request) => {
    if (url.pathname === `${tenantRpc}/List`) return listTenants();
    expect(url.pathname).toBe(`${tenantRpc}/Get`);
    expect(JSON.parse(url.searchParams.get('message') ?? (await new Response(request?.body).text()))).toEqual({
      id: 'tenant-a',
    });
    return Response.json({ object: tenantA });
  });
  expect(await screen.findByRole('link', { name: 'customer' })).toHaveAttribute('href', '/admin/tenants/tenant-a');
});

it.each([
  ['denied', forbidden],
  ['mismatched ID', () => Response.json({ object: tenantB })],
])('renders a plain organization name when Get is %s', async (_case, response) => {
  const requests = setup(`${subscriptionPath}/view/subscription`, (url) =>
    url.pathname === `${tenantRpc}/List` ? listTenants() : response(),
  );
  expect(await screen.findByText('customer')).toBeVisible();
  await waitFor(() => expect(requests).toContain(`${tenantRpc}/Get`));
  expect(screen.queryByRole('link', { name: 'customer' })).not.toBeInTheDocument();
  expect(requests).not.toContain(`${prefix}/ai_grid.v1.Tenants/List`);
});

it('leaves an unmapped organization ID as plain text without looking it up by name', async () => {
  const requests = setup(`${subscriptionPath}/view/subscription`, () => listTenants(), 'org-unmapped');
  expect(await screen.findByText('org-unmapped')).toBeVisible();
  await waitFor(() => expect(requests).toContain(`${tenantRpc}/List`));
  expect(requests).not.toContain(`${tenantRpc}/Get`);
  expect(screen.queryByRole('link', { name: 'org-unmapped' })).not.toBeInTheDocument();
});

it.each([
  ['Loading organizations', () => new Promise<Response>(() => undefined)],
  ['No mapped organizations', () => Response.json({ items: [], total: 0, size: 0 })],
  ['Unable to load organizations: Tenant access is denied', forbidden],
])('shows %s in the customer selector and never falls back', async (message, response) => {
  const requests = setup(`${subscriptionPath}/create`, response);
  expect(await screen.findByText(message)).toBeVisible();
  expect(screen.getByRole('combobox', { name: 'Organization' })).toBeDisabled();
  expect(requests).not.toContain(`${prefix}/ai_grid.v1.Tenants/List`);
});

it('keeps the public Tenant fixture disabled in production', async () => {
  vi.stubEnv('DEV', false);
  const requests = setup(`${subscriptionPath}/create`, () => listTenants());
  expect(await screen.findByRole('heading', { name: 'Unable to load AI grid API configuration' })).toBeVisible();
  expect(requests).not.toContain(`${tenantRpc}/List`);
});
