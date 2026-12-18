import { cleanup, render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, expect, it, vi } from 'vitest';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';
import '../pages/subscriptions/CreateSubscriptionPage';
import '../pages/subscriptions/EditSubscriptionPage';
import '../pages/subscriptions/ViewSubscriptionPage';

const prefix = '/api/plugin/ai-grid-provider-console';
const list = '/extensions/ai-grid/subscriptions';
const publicApi = '/api/fulfillment/osac.public.v1';
const tenant = { id: 'tenant-a', metadata: { name: 'Research organization' } };
const model = { id: 'granite', metadata: { name: 'granite' }, status: { state: 'MODEL_STATE_READY' } };
const ref = {
  name: 'granite',
  namespace: 'maas',
  modelId: 'granite',
  unlimited: true,
  billingRate: { perToken: '0.07' },
  guardrails: [{ refName: 'guard' }],
};
const initial = {
  id: 'research',
  metadata: { name: 'research', version: 13, annotations: { preserved: 'value' } },
  spec: {
    owner: { groups: ['operators'], users: ['runner'] },
    modelRefs: [ref],
    organization: { id: tenant.id },
    tokenMetadata: { costCenter: 'billing' },
    guardrails: [{ refName: 'guard' }],
    priority: 1,
    inferencePriority: 10,
  },
  status: { phase: 'Active' },
};

interface FixtureOptions {
  writeStatus?: number;
  unresolvedEdit?: boolean;
  createCollision?: boolean;
  tenantStatus?: number;
  subscriptionsPaused?: boolean;
  finalizer?: boolean;
  equivalentUpdate?: boolean;
  concurrentEdit?: boolean;
}

const setup = (path: string, options: FixtureOptions = {}) => {
  let subscription: (typeof initial & { metadata: { deletionTimestamp?: string } }) | undefined = initial;
  const messages: { method: string; input: object }[] = [];
  vi.stubGlobal('fetch', async (url: string, request?: RequestInit) => {
    const { pathname, searchParams } = new URL(url, window.location.origin);
    if (pathname === `${prefix}/api/v1/user`) {
      return Response.json({ data: { username: 'test-admin', groups: [], isProviderAdmin: true } });
    }
    if (pathname === `${prefix}/api/v1/provider-config`) {
      return Response.json({
        data: {
          apiRouting: JSON.stringify({
            tenants: 'fulfillment',
            models: 'fulfillment',
            subscriptions: 'fulfillment',
            writesPaused: options.subscriptionsPaused ? ['subscriptions'] : [],
            tenantOrganizationIds: { 'tenant-a': 'org-a' },
          }),
        },
      });
    }
    if (pathname === `${prefix}/ai_grid.v1.Clusters/List`) return Response.json({ items: [] });
    const body = searchParams.get('message') ?? (await new Response(request?.body).text());
    const input = JSON.parse(body || '{}') as object;
    messages.push({ method: pathname, input });
    switch (pathname) {
      case `${publicApi}.Tenants/List`:
        return Response.json({ size: 1, total: 1, items: [tenant] });
      case `${publicApi}.Tenants/Get`:
        return options.tenantStatus
          ? Response.json(
              { code: 'permission_denied', message: 'Tenant access denied' },
              { status: options.tenantStatus },
            )
          : Response.json({ object: tenant });
      case `${publicApi}.Models/List`:
        return Response.json({ items: [model], total: 1, size: 1 });
      case `${publicApi}.Subscriptions/List`:
        return Response.json({
          items: subscription ? [subscription] : [],
          total: subscription ? 1 : 0,
          size: subscription ? 1 : 0,
        });
      case `${publicApi}.Subscriptions/Get`:
        return subscription
          ? Response.json({
              object: subscription,
              authPolicies: [{ id: `${subscription.id}-policy`, phase: 'Active' }],
            })
          : Response.json({ code: 'not_found' }, { status: 404 });
      case `${publicApi}.Subscriptions/Create`: {
        if (options.createCollision) {
          return Response.json(
            { code: 'already_exists', message: 'Subscription "research" already exists' },
            { status: 409 },
          );
        }
        const { object } = input as { object: typeof initial };
        const modelRefs = object.spec.modelRefs.map((ref) => ({
          ...ref,
          namespace: ref.namespace || 'custom-maas',
          modelId: ref.name,
        }));
        subscription = {
          ...object,
          metadata: { ...object.metadata, version: 1 },
          spec: { ...object.spec, modelRefs },
          status: { phase: 'Active' },
        };
        return Response.json({ object: subscription, authPolicy: { id: 'new-research-policy' } });
      }
      case `${publicApi}.Subscriptions/Update`: {
        if (options.writeStatus === 409)
          return Response.json({ code: 'aborted', message: 'Conflict in fixture' }, { status: 409 });
        if (options.writeStatus === 403)
          return Response.json({ code: 'permission_denied', message: 'Write access denied' }, { status: 403 });
        if (options.unresolvedEdit) {
          return Response.json({ code: 'internal', message: 'Update outcome unknown' }, { status: 500 });
        }
        const payload = input as { object: { spec: Partial<typeof initial.spec> } };
        subscription = {
          ...initial,
          metadata: { ...initial.metadata, version: options.equivalentUpdate ? 13 : 14 },
          spec: { ...initial.spec, ...payload.object.spec },
        };
        if (options.writeStatus === 500)
          return Response.json({ code: 'internal', message: 'Response enrichment failed' }, { status: 500 });
        const response = Response.json({ object: subscription });
        if (options.concurrentEdit) {
          subscription = {
            ...subscription,
            metadata: { ...subscription.metadata, version: 15 },
            spec: { ...subscription.spec, priority: 99 },
          };
        }
        return response;
      }
      case `${publicApi}.Subscriptions/Delete`:
        subscription = options.finalizer
          ? { ...initial, metadata: { ...initial.metadata, deletionTimestamp: '2026-12-15T13:00:00Z', version: 14 } }
          : undefined;
        return Response.json({});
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
  return messages;
};

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.sessionStorage.clear();
});

it('updates only priority with a lock, verifies the current tenant, and reads the subscription back', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`);

  expect(await screen.findByRole('link', { name: 'Research organization' })).toHaveAttribute(
    'href',
    '/admin/tenants/tenant-a',
  );
  await openAction(user, 'Edit');

  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByRole('heading', { name: 'research', level: 1 })).toBeVisible();
  await waitFor(() => expect(screen.getByTestId('subscription-priority')).toHaveTextContent('42'));
  expect(messages.filter(({ method }) => method === `${publicApi}.Subscriptions/Update`)).toEqual([
    {
      method: `${publicApi}.Subscriptions/Update`,
      input: {
        object: { id: 'research', metadata: { name: 'research', version: 13 }, spec: { priority: 42 } },
        updateMask: 'spec.priority',
        lock: true,
      },
    },
  ]);
  const updateIndex = messages.findIndex(({ method }) => method === `${publicApi}.Subscriptions/Update`);
  expect(messages.slice(0, updateIndex)).toContainEqual({
    method: `${publicApi}.Tenants/Get`,
    input: { id: 'tenant-a' },
  });
  expect(messages.slice(updateIndex + 1)).toContainEqual({
    method: `${publicApi}.Subscriptions/Get`,
    input: { id: 'research' },
  });
});

const openAction = async (user: ReturnType<typeof userEvent.setup>, action: string) => {
  await user.click(await screen.findByRole('button', { name: 'Actions for research' }));
  await user.click(screen.getByRole('menuitem', { name: action }));
};

it('acknowledges the saved revision when a later read returns a concurrent edit', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { concurrentEdit: true });
  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByText('Changes to subscription research saved')).toBeVisible();
  await waitFor(() => expect(screen.getByTestId('subscription-priority')).toHaveTextContent('99'));
  expect(messages.filter(({ method }) => method.endsWith('.Subscriptions/Update'))).toHaveLength(1);
});

const addOwner = async (user: ReturnType<typeof userEvent.setup>, which: 'group' | 'user', name: string) => {
  await user.click(screen.getByRole('combobox', { name: which === 'group' ? 'Groups' : 'Users' }));
  await user.paste(name);
  const option = await screen.findByRole('option', { name: `Add ${which} "${name}"` });
  await user.click(option.querySelector('button') ?? option);
  await user.keyboard('{Escape}');
};

const fillNewSubscription = async (user: ReturnType<typeof userEvent.setup>, name: string) => {
  await user.type(await screen.findByTestId('subscription-name-desc-name'), name);
  await user.click(await screen.findByRole('combobox', { name: 'Organization' }));
  await user.click(screen.getByRole('option', { name: 'Research organization' }));
  await addOwner(user, 'user', 'runner');
  await user.click(screen.getByTestId('add-models-button'));
  await user.click(screen.getByTestId('toggle-model-granite'));
  await user.click(screen.getByTestId('confirm-add-models'));
  await user.click(screen.getByRole('checkbox', { name: 'Unlimited access for granite' }));
};

it('creates an unlimited subscription for a verified OSAC tenant and user with its public ID', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/create`);
  await fillNewSubscription(user, 'New research');
  await user.type(screen.getByRole('spinbutton', { name: 'Inference priority' }), '3');

  await addOwner(user, 'group', 'other/team');
  const submit = screen.getByRole('button', { name: 'Create subscription' });
  expect(submit).toBeDisabled();
  expect(screen.getByText('Enter unqualified group names or a supported OpenShift system group.')).toBeVisible();
  await user.click(screen.getByRole('button', { name: 'Remove other/team' }));
  expect(submit).toBeEnabled();
  await user.click(submit);

  await user.click(await screen.findByRole('link', { name: 'New research' }));
  expect(await screen.findByText('new-research-policy')).toBeVisible();
  const createIndex = messages.findIndex(({ method }) => method === `${publicApi}.Subscriptions/Create`);
  expect(messages[createIndex].input).toEqual({
    object: expect.objectContaining({
      id: 'new-research',
      metadata: expect.objectContaining({ name: 'new-research' }),
      spec: expect.objectContaining({
        organization: { id: 'tenant-a' },
        owner: { users: ['runner'] },
        inferencePriority: 3,
        modelRefs: [{ name: 'granite', unlimited: true }],
      }),
    }),
  });
  expect(messages.slice(createIndex + 1)).toContainEqual({
    method: `${publicApi}.Subscriptions/Get`,
    input: { id: 'new-research' },
  });
});

it('links to the existing public subscription after an ID conflict without claiming the create succeeded', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/create`, { createCollision: true });
  const organization = await screen.findByRole('combobox', { name: 'Organization' });
  expect(organization).toHaveValue('');
  await fillNewSubscription(user, 'Research');
  await user.click(screen.getByRole('button', { name: 'Create subscription' }));

  const collision = await screen.findByRole('link', { name: 'research' });
  expect(collision).toHaveAttribute('href', `${list}/view/research`);
  expect(screen.getByTestId('subscription-name-desc-name')).toHaveValue('Research');
  expect(screen.getByText('Unable to create subscription')).toBeVisible();
  expect(messages.filter(({ method }) => method.endsWith('.Subscriptions/Create'))).toHaveLength(1);
  expect(messages.some(({ method }) => method.endsWith('.Subscriptions/Get'))).toBe(false);
});

it.each([409, 403])('does not retry a public edit refused with status %s', async (writeStatus) => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { writeStatus });
  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByRole('button', { name: 'Save changes' })).toBeEnabled();
  expect(await screen.findByText(writeStatus === 403 ? /Write access denied/ : /Conflict in fixture/)).toBeVisible();
  expect(messages.filter(({ method }) => method.endsWith('.Subscriptions/Update'))).toHaveLength(1);
});

it('requires deletion confirmation, sends the current version and verifies absence', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`);
  await openAction(user, 'Delete');
  const dialog = await screen.findByRole('dialog', { name: 'Delete subscription?' });
  expect(within(dialog).getByRole('button', { name: 'Delete' })).toBeDisabled();
  await user.click(within(dialog).getByRole('button', { name: 'Cancel' }));
  expect(messages.some(({ method }) => method.endsWith('/Delete'))).toBe(false);

  await openAction(user, 'Delete');
  const confirmation = await screen.findByRole('dialog', { name: 'Delete subscription?' });
  await user.type(within(confirmation).getByRole('textbox'), 'research');
  await user.click(within(confirmation).getByRole('button', { name: 'Delete' }));

  expect(await screen.findByText('No subscriptions')).toBeVisible();
  const deleteIndex = messages.findIndex(({ method }) => method === `${publicApi}.Subscriptions/Delete`);
  expect(messages[deleteIndex].input).toEqual({ id: 'research', resourceVersion: 13 });
  expect(messages.slice(deleteIndex + 1)).toContainEqual({
    method: `${publicApi}.Subscriptions/Get`,
    input: { id: 'research' },
  });
});

it('keeps an unverified tenant name plain and blocks mutation', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { tenantStatus: 403 });
  expect(await screen.findByText('Research organization')).toBeVisible();
  expect(screen.queryByRole('link', { name: 'Research organization' })).not.toBeInTheDocument();
  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled();
  expect(messages.some(({ method }) => method.endsWith('/Update'))).toBe(false);
});

it('reconciles an Internal after a public edit with one mutation and a public readback', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { writeStatus: 500 });
  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await screen.findByText('Changes to subscription research saved')).toBeVisible();
  const updateIndex = messages.findIndex(({ method }) => method.endsWith('.Subscriptions/Update'));
  expect(messages.slice(updateIndex + 1)).toContainEqual({
    method: `${publicApi}.Subscriptions/Get`,
    input: { id: 'research' },
  });
  expect(messages.filter(({ method }) => method.endsWith('.Subscriptions/Update'))).toHaveLength(1);
});

it('blocks a second public edit while the first write remains unconfirmed', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { writeStatus: 500, unresolvedEdit: true });
  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '42');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await screen.findByRole('heading', { name: 'research', level: 1 })).toBeVisible();

  await openAction(user, 'Edit');
  await user.clear(await screen.findByRole('spinbutton', { name: 'Priority' }));
  await user.type(screen.getByRole('spinbutton', { name: 'Priority' }), '43');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));
  expect(await screen.findByText(/An earlier operation must be reconciled/)).toBeVisible();
  expect(messages.filter(({ method }) => method.endsWith('.Subscriptions/Update'))).toHaveLength(1);
});

it('preserves the billing rate and guardrails on a model when replacing its token limits', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`);
  await openAction(user, 'Edit');
  await user.click(await screen.findByRole('checkbox', { name: 'Unlimited access for granite' }));
  await user.click(screen.getByTestId('add-token-limit-0'));
  await user.click(screen.getByTestId('save-rate-limits'));
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByRole('heading', { name: 'research', level: 1 })).toBeVisible();
  expect(messages.find(({ method }) => method.endsWith('.Subscriptions/Update'))?.input).toEqual({
    object: {
      id: 'research',
      metadata: { name: 'research', version: 13 },
      spec: {
        modelRefs: [
          {
            name: 'granite',
            namespace: 'maas',
            billingRate: { perToken: '0.07' },
            guardrails: [{ refName: 'guard' }],
            tokenRateLimits: [expect.objectContaining({ limit: expect.any(String), window: expect.any(String) })],
          },
        ],
      },
    },
    updateMask: 'spec.modelRefs',
    lock: true,
  });
});

it('confirms a delete request while a finalizer still holds the subscription', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { finalizer: true });
  await openAction(user, 'Delete');
  const confirmation = await screen.findByRole('dialog', { name: 'Delete subscription?' });
  await user.type(within(confirmation).getByRole('textbox'), 'research');
  await user.click(within(confirmation).getByRole('button', { name: 'Delete' }));

  expect(await screen.findByText('Deletion requested for subscription research')).toBeVisible();
  const deleteIndex = messages.findIndex(({ method }) => method === `${publicApi}.Subscriptions/Delete`);
  expect(messages.slice(deleteIndex + 1)).toContainEqual({
    method: `${publicApi}.Subscriptions/Get`,
    input: { id: 'research' },
  });
});

it('accepts a confirmed equivalent update when the backend retains the locked version', async () => {
  const user = userEvent.setup();
  const messages = setup(`${list}/view/research`, { equivalentUpdate: true });
  await openAction(user, 'Edit');
  await user.type(await screen.findByRole('textbox', { name: 'Description' }), ' ');
  await user.click(screen.getByRole('button', { name: 'Save changes' }));

  expect(await screen.findByText('No changes were needed for subscription research')).toBeVisible();
  expect(messages.filter(({ method }) => method === `${publicApi}.Subscriptions/Update`)).toHaveLength(1);
});
