import { create } from '@bufbuild/protobuf';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, expect, it, vi } from 'vitest';
import AIGridContextProvider from './AIGridContextProvider';
import AIGridRoutes from './AIGridRoutes';
import { SubscriptionSchema } from '../gen-fulfillment/osac/public/v1/subscription_type_pb';
import { sentFulfillmentSubscriptionFields, type WriteFields } from '../notifications/writeFields';
import { READBACK_MS, READY_MS } from '../notifications/writeWatches';
import { watchesKey } from '../notifications/storageKeys';
import type { WriteOp } from '../notifications/writeText';

const base = '/extensions/ai-grid/subscriptions';
const prefix = '/api/plugin/ai-grid-provider-console';
const publicService = '/api/fulfillment/osac.public.v1.Subscriptions';
const providerService = `${prefix}/ai_grid.v1.Subscriptions`;
const owner = 'test-admin';
const object = {
  id: 'research',
  metadata: { name: 'research', version: 2 },
  spec: { modelRefs: [{ name: 'granite', namespace: 'maas' }] },
  status: { phase: 'Active' },
};

const setup = ({
  op = 'create',
  since = Date.now(),
  stage = 'ready',
  resumed = false,
  initialStatus,
  routing,
  authorized = true,
  expected = { displayName: '' },
  answer = () => result('Active'),
}: {
  op?: WriteOp;
  since?: number;
  stage?: string;
  resumed?: boolean;
  initialStatus?: string;
  routing?: { subscriptions: 'fulfillment'; models: 'fulfillment' };
  authorized?: boolean;
  expected?: WriteFields;
  answer?: () => Response;
} = {}) => {
  if (!resumed)
    window.sessionStorage.setItem(
      watchesKey(owner),
      JSON.stringify([
        {
          key: 'subscription-watch',
          origin: 'fulfillment',
          subject: 'subscription',
          op,
          stage,
          since,
          id: 'research',
          name: 'research',
          version: 1,
          expected,
          initialStatus,
        },
      ]),
    );
  const requests: string[] = [];
  vi.stubGlobal('fetch', async (url: string) => {
    const { pathname } = new URL(url, window.location.origin);
    requests.push(pathname);
    if (pathname === `${prefix}/api/v1/user`) {
      return Response.json({ data: { username: owner, groups: [], isProviderAdmin: authorized } });
    }
    if (pathname === `${prefix}/api/v1/provider-config`) {
      return Response.json({ data: { apiRouting: routing ? JSON.stringify(routing) : undefined } });
    }
    if (pathname === `${publicService}/Get`) return answer();
    if (pathname === `${publicService}/List`) return Response.json({ items: [object], total: 1, size: 1 });
    if (pathname === `${providerService}/List`) return Response.json({ items: [object] });
    if (pathname === `${providerService}/Get`) return Response.json({ object });
    if (pathname === `${prefix}/ai_grid.v1.Tenants/List`) return Response.json({ items: [] });
    if (pathname === `${prefix}/ai_grid.v1.Models/List`) return Response.json({ items: [] });
    throw new Error(`Unexpected request ${pathname}`);
  });
  render(
    <MemoryRouter initialEntries={[base]}>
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
  window.sessionStorage.clear();
});

it('resumes a public subscription watch after rollback, with both active policy and subscription in history', async () => {
  const user = userEvent.setup();
  const requests = setup();
  await screen.findByRole('link', { name: 'research' }, { timeout: 3000 });
  await user.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  const history = await screen.findByRole('dialog', { name: 'AI grid notifications' });
  expect(await within(history).findByText('Subscription research is active')).toBeVisible();
  expect(requests.filter((request) => request.startsWith(publicService))).toEqual([`${publicService}/Get`]);
  expect(requests.filter((request) => request.startsWith(providerService))).toEqual([`${providerService}/List`]);
  await user.click(within(history).getByRole('button', { name: 'View subscription' }));
  expect(await screen.findByText('This subscription link uses a different API')).toBeVisible();
  expect(requests).not.toContain(`${providerService}/Get`);
});

const publicRouting = { subscriptions: 'fulfillment', models: 'fulfillment' } as const;
const result = (phase: string, policyPhase = phase, modelPhase = 'Ready') =>
  Response.json({
    object: { ...object, status: { phase } },
    authPolicies: [{ id: 'research-policy', phase: policyPhase }],
    modelRegistrations: [{ name: 'granite', namespace: 'maas', phase: modelPhase }],
  });

it('switches a pending subscription to active after reload when its model registration is ready', async () => {
  const user = userEvent.setup();
  setup({ routing: publicRouting, answer: () => result('Active', 'Active', 'Pending') });
  expect(await screen.findByText('Subscription research is pending')).toBeVisible();
  expect(screen.queryByText('Subscription research is active')).not.toBeInTheDocument();

  cleanup();
  const requests = setup({ resumed: true, routing: publicRouting, answer: () => result('Active') });
  expect(await screen.findByText('Subscription research is active')).toBeVisible();
  await user.click(await screen.findByRole('button', { name: 'AI grid notifications' }));
  const history = await screen.findByRole('dialog', { name: 'AI grid notifications' });
  await user.click(within(history).getByRole('button', { name: 'View subscription' }));
  expect(await screen.findByRole('heading', { level: 1, name: 'research' })).toBeVisible();
  expect(requests.some((request) => request.startsWith(providerService))).toBe(false);
});

it('continues watching after Fulfillment confirms Git persistence without live observations', async () => {
  setup({
    answer: () =>
      Response.json({
        object: {
          ...object,
          status: {
            phase: 'Active',
            conditions: [
              { type: 'Ready', status: 'CONDITION_STATUS_TRUE', reason: 'SavedToGit' },
              { type: 'Mirrored', status: 'CONDITION_STATUS_FALSE', reason: 'ObservationsUnavailable' },
            ],
          },
        },
        authPolicies: [{ id: 'research-policy' }],
        modelRegistrations: [{ name: 'granite', namespace: 'maas' }],
      }),
  });
  expect(await screen.findByText('Subscription research saved to Git')).toBeVisible();
  expect(screen.queryByText('Subscription research is active')).not.toBeInTheDocument();
  expect(JSON.parse(sessionStorage.getItem(watchesKey(owner)) ?? '[]')).toEqual([
    expect.objectContaining({ stage: 'ready' }),
  ]);
});

it('reconciles a lost edit against advanced matching fields and reports a new access observation', async () => {
  const reads = setup({
    op: 'update',
    stage: 'readback',
    initialStatus: '["Pending",[["research-policy","Pending"]],["Pending"]]',
    answer: () => result('Active'),
  });
  expect(await screen.findByText('Changes to subscription research saved')).toBeVisible();
  cleanup();
  const resumedRequests = setup({ resumed: true, answer: () => result('Active') });
  expect(await screen.findByText('Subscription research reports active access')).toBeVisible();
  expect(screen.getByText('Check customer access to verify the changes are in effect.')).toBeVisible();
  expect([...reads, ...resumedRequests].filter((path) => path.startsWith(publicService))).toEqual([
    `${publicService}/Get`,
    `${publicService}/Get`,
  ]);
});

const wantedRef = {
  name: 'granite',
  unlimited: true,
  billingRate: { perToken: '0.07' },
  guardrails: [{ refName: 'guard', checks: ['input'] }],
};

const expectedModelRef = (namespace = '') =>
  sentFulfillmentSubscriptionFields(
    create(SubscriptionSchema, { spec: { modelRefs: [{ ...wantedRef, namespace }] } }),
    ['spec.model_refs'],
  );

it('reconciles an implicit model namespace with a model joined by Fulfillment', async () => {
  setup({
    op: 'update',
    stage: 'readback',
    expected: expectedModelRef(),
    answer: () =>
      Response.json({
        object: { ...object, spec: { modelRefs: [{ ...wantedRef, namespace: 'custom-maas', modelId: 'granite' }] } },
      }),
  });
  expect(await screen.findByText('Changes to subscription research saved')).toBeVisible();
});

it.each([
  ['namespace', '', { ...wantedRef, namespace: 'other' }],
  ['billing rate', 'maas', { ...wantedRef, namespace: 'maas', billingRate: { perToken: '0.08' } }],
  ['guardrails', 'maas', { ...wantedRef, namespace: 'maas', guardrails: [{ refName: 'guard', checks: ['output'] }] }],
] as const)(
  'does not confirm a lost edit with a different model reference %s',
  async (_field, namespace, returnedRef) => {
    setup({
      op: 'update',
      since: Date.now() - READBACK_MS,
      stage: 'readback',
      expected: expectedModelRef(namespace),
      answer: () => Response.json({ object: { ...object, spec: { modelRefs: [returnedRef] } } }),
    });
    expect(await screen.findByText(/Fulfillment did not return the expected subscription fields/)).toBeVisible();
    expect(screen.queryByText('Changes to subscription research saved')).not.toBeInTheDocument();
    expect(JSON.parse(sessionStorage.getItem(watchesKey(owner)) ?? '[]')).toEqual([
      expect.objectContaining({ stage: 'readback', unconfirmed: true }),
    ]);
  },
);

it('reports a finalizing subscription as requested and confirms deletion after reload', async () => {
  const reads = setup({
    op: 'delete',
    stage: 'readback',
    answer: () =>
      Response.json({
        object: { ...object, metadata: { ...object.metadata, deletionTimestamp: '2026-12-15T16:00:00Z' } },
      }),
  });
  expect(await screen.findByText('Deletion requested for subscription research')).toBeVisible();
  cleanup();
  const resumedRequests = setup({
    resumed: true,
    answer: () => Response.json({ code: 'not_found' }, { status: 404 }),
  });
  expect(await screen.findByText('Subscription research deleted')).toBeVisible();
  expect([...reads, ...resumedRequests].filter((request) => request.startsWith(publicService))).toEqual([
    `${publicService}/Get`,
    `${publicService}/Get`,
  ]);
});

it('reports a degraded policy after the readiness window', async () => {
  setup({ since: Date.now() - READY_MS, answer: () => result('Active', 'Degraded') });
  expect(await screen.findByText("Subscription research isn't active")).toBeVisible();
});

it('retains an unknown operation after access loss without a provider readback or replay', async () => {
  const requests = setup({
    stage: 'readback',
    answer: () => Response.json({ code: 'permission_denied' }, { status: 403 }),
  });
  expect(
    await screen.findByText('Access to its Fulfillment status was lost. Check the operation before retrying.'),
  ).toBeVisible();
  expect(JSON.parse(sessionStorage.getItem(watchesKey(owner)) ?? '[]')).toEqual([
    expect.objectContaining({ origin: 'fulfillment', stage: 'readback', unconfirmed: true }),
  ]);
  expect(requests.filter((request) => request.startsWith(publicService))).toEqual([`${publicService}/Get`]);
  expect(requests).not.toContain(`${providerService}/Get`);
  expect(requests).not.toContain(`${providerService}/Create`);
});

it('rechecks a held subscription write at Fulfillment after rollback', async () => {
  const user = userEvent.setup();
  let allowed = false;
  const requests = setup({
    op: 'update',
    stage: 'readback',
    answer: () => (allowed ? result('Active') : Response.json({ code: 'permission_denied' }, { status: 403 })),
  });

  const recheck = await screen.findByRole('button', { name: 'Recheck at Fulfillment' });
  allowed = true;
  await user.click(recheck);

  expect(await screen.findByText('Changes to subscription research saved')).toBeVisible();
  expect(screen.queryByText('Unconfirmed subscription operation for research')).not.toBeInTheDocument();
  expect(requests.filter((request) => request.startsWith(publicService))).toEqual([
    `${publicService}/Get`,
    `${publicService}/Get`,
  ]);
  expect(requests).not.toContain(`${providerService}/Get`);
  expect(requests).not.toContain(`${providerService}/Update`);
});

it.each([
  ['create', 'ready', 'permission_denied', 403],
  ['update', 'changes', 'unauthenticated', 401],
] as const)(
  'ends the status watch for an acknowledged %s after losing read access',
  async (op, stage, code, status) => {
    setup({ op, stage, answer: () => Response.json({ code }, { status }) });

    expect(
      await screen.findByText('The write was saved, but access to its Fulfillment status was lost.'),
    ).toBeVisible();
    expect(JSON.parse(sessionStorage.getItem(watchesKey(owner)) ?? '[]')).toEqual([]);
  },
);

it('does not resume administrative public watches for a non-provider identity', async () => {
  const requests = setup({ authorized: false });
  expect(await screen.findByRole('heading', { name: 'No access' })).toBeVisible();
  expect(requests.some((request) => request.startsWith(publicService))).toBe(false);
});
