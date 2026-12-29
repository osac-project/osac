import { create, type MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError, createRouterTransport } from '@connectrpc/connect';
import { act, render, screen } from '@testing-library/react';
import { useEffect } from 'react';
import { BackendProvider } from '../api/connect/BackendProvider';
import { fakeClients } from '../api/connect/testing';
import { memoryStorage } from '../__tests__/memoryStorage';
import {
  ModelDeploymentState,
  ModelPhase,
  ModelSchema,
  ModelState,
} from '../gen-fulfillment/osac/public/v1/model_type_pb';
import { Models } from '../gen-fulfillment/osac/public/v1/models_service_pb';
import { toModelView } from '../pages/models/modelView';
import { BackgroundWritesProvider } from './BackgroundWritesProvider';
import {
  NotificationResponseStatus,
  NotificationWatcherContext,
  type NotificationWatcherItem,
} from './useNotificationWatcher';
import { NotificationsProvider } from './NotificationsProvider';
import { watchesKey } from './storageKeys';
import { type BackgroundWritesValue, useBackgroundWrites } from './useBackgroundWrites';
import { useNotifications } from './useNotifications';
import { sentFulfillmentModelFields } from './writeFields';
import { READBACK_MS, READBACK_POLL_MS, READY_MS, statusOf } from './writeWatches';

const widget = {
  subject: 'model',
  origin: 'fulfillment',
  op: 'create',
  id: 'widget',
  name: 'Widget',
} as const;

const setup = (read: () => MessageInitShape<typeof ModelSchema> | undefined, storage = memoryStorage()) => {
  let clock = Date.now();
  const watchers = new Map<string | undefined, { item: NotificationWatcherItem; controller: AbortController }>();
  const watchContext = {
    registerNotification: (item: NotificationWatcherItem) => {
      watchers.set(item.id, { item, controller: new AbortController() });
    },
    unregisterNotification: (id: string) => {
      watchers.get(id)?.controller.abort();
      watchers.delete(id);
    },
  };
  const poll = async (ms = 0) => {
    clock += ms;
    await act(async () => {
      for (const { item, controller } of [...watchers.values()]) {
        const result = await item.callback(controller.signal);
        if (result.status !== NotificationResponseStatus.REPOLL) watchers.delete(item.id);
      }
    });
  };
  const providerGet = vi.fn(() => ({ object: undefined }));
  const provider = fakeClients({ models: { get: providerGet } });
  const publicGet = vi.fn(() => {
    const object = read();
    if (!object) throw new ConnectError('Model was not found.', Code.NotFound);
    return { object: create(ModelSchema, object) };
  });
  const fulfillmentModelTransport = createRouterTransport((router) => router.service(Models, { get: publicGet }));
  const recoveryPolicy = { canReplayCreate: () => false, canRecordVerifiedOutcome: () => false };
  let writes: BackgroundWritesValue | undefined;
  const Capture = () => {
    const value = useBackgroundWrites();
    const { notifications } = useNotifications();
    useEffect(() => {
      writes = value;
    }, [value]);
    return (
      <ul>
        {notifications.map(({ id, title }) => (
          <li key={id}>{title}</li>
        ))}
      </ul>
    );
  };
  const tree = () => (
    <BackendProvider transport={provider.transport} checkSession={() => undefined}>
      <NotificationsProvider storage={storage.get} owner="operator">
        <NotificationWatcherContext.Provider value={watchContext}>
          <BackgroundWritesProvider
            storage={storage.get}
            owner="operator"
            now={() => clock}
            fulfillmentStatusTransport={fulfillmentModelTransport}
            recoveryPolicy={recoveryPolicy}
          >
            <Capture />
          </BackgroundWritesProvider>
        </NotificationWatcherContext.Provider>
      </NotificationsProvider>
    </BackendProvider>
  );
  const app = render(tree());
  const submit: BackgroundWritesValue['submitWrite'] = (...args) => {
    if (!writes) throw new Error('Write provider is unavailable.');
    return writes.submitWrite(...args);
  };
  return { app, tree, storage, publicGet, providerGet, submit, poll };
};

it('reports a successful public Create as accepted while the model is still Pending', async () => {
  const { publicGet, submit, storage, poll } = setup(() => ({
    id: 'widget',
    metadata: { version: 1 },
    status: { phase: ModelPhase.PENDING },
  }));
  const createModel = vi.fn(async () => undefined);
  await act(async () => expect(await submit(widget, createModel)).toBe('done'));

  expect(await screen.findByText('Model Widget accepted')).toBeVisible();
  expect(screen.queryByText('Model Widget saved to Git')).not.toBeInTheDocument();
  await poll();
  expect(publicGet).toHaveBeenCalledOnce();
  expect(createModel).toHaveBeenCalledOnce();
  expect(JSON.parse(storage.values.get(watchesKey('operator')) ?? '[]')).toContainEqual(
    expect.objectContaining({ origin: 'fulfillment', stage: 'ready' }),
  );
});

it('resumes a lost Internal response at its origin and replaces progress with readiness after reload', async () => {
  const request = { id: 'widget', spec: { model: { uri: 'hf://fixture/widget' }, replicas: 1 } };
  const lost = vi.fn(async () => {
    throw new ConnectError('Response mapping failed.', Code.Internal);
  });
  const first = setup(() => undefined);
  const expected = await sentFulfillmentModelFields(request);
  await act(async () => expect(await first.submit({ ...widget, expected }, lost)).toBe('pending'));
  expect(screen.getByText('Request sent for model Widget')).toBeVisible();
  first.app.unmount();

  let status: MessageInitShape<typeof ModelSchema>['status'] = { reason: 'SavedToGit' };
  const second = setup(() => ({ ...request, metadata: { version: 1 }, status }), first.storage);
  await second.poll();
  await second.poll(READBACK_POLL_MS);
  expect(screen.getAllByRole('listitem')).toHaveLength(1);
  expect(screen.getByText('Model Widget saved to Git')).toBeVisible();

  status = { state: ModelState.SYNCING };
  await second.poll(READBACK_POLL_MS);
  expect(screen.getByText('Model Widget is syncing')).toBeVisible();
  status = { phase: ModelPhase.PARTIALLY_AVAILABLE };
  await second.poll(READBACK_POLL_MS);
  expect(screen.getByText('Model Widget is partially ready')).toBeVisible();
  status = { phase: ModelPhase.READY };
  await second.poll(READBACK_POLL_MS);
  expect(screen.getByText('Model Widget is ready')).toBeVisible();
  expect(screen.getAllByRole('listitem')).toHaveLength(1);
  expect(first.providerGet).not.toHaveBeenCalled();
  expect(second.providerGet).not.toHaveBeenCalled();
  expect(lost).toHaveBeenCalledOnce();
  expect(first.storage.values.has(watchesKey('operator'))).toBe(false);
});

it('tracks an accepted delete until public Get returns NotFound', async () => {
  let exists = true;
  const { submit, providerGet, poll } = setup(() => (exists ? { id: 'widget', metadata: { version: 2 } } : undefined));
  const remove = vi.fn(async () => undefined);
  await act(async () => expect(await submit({ ...widget, op: 'delete', version: 1 }, remove)).toBe('done'));
  expect(screen.getByText('Deleting model Widget')).toBeVisible();
  await poll();
  exists = false;
  await poll(READBACK_POLL_MS);
  expect(screen.getByText('Model Widget deleted')).toBeVisible();
  expect(screen.getAllByRole('listitem')).toHaveLength(1);
  expect(remove).toHaveBeenCalledOnce();
  expect(providerGet).not.toHaveBeenCalled();
});

it('holds a lost edit with the same version but accepts an acknowledged no-op', async () => {
  const edit = { ...widget, op: 'update', version: 4 } as const;
  const request = { id: 'widget', spec: { replicas: 2 } };
  const expected = await sentFulfillmentModelFields(request, ['spec.replicas']);
  const sameVersion = () => ({ ...request, metadata: { version: 4 } });
  const first = setup(sameVersion);
  await act(async () =>
    expect(
      await first.submit(
        edit,
        async () => ({ version: 4 }),
        undefined,
        (answer) => answer.version,
      ),
    ).toBe('done'),
  );
  expect(screen.getByText('No changes were needed for model Widget')).toBeVisible();
  expect(first.publicGet).not.toHaveBeenCalled();

  await act(async () => {
    expect(
      await first.submit({ ...edit, expected }, async () => {
        throw new ConnectError('Response lost.', Code.Unavailable);
      }),
    ).toBe('pending');
  });
  await first.poll(READBACK_MS);
  expect(screen.getByText('Unable to reconcile model Widget')).toBeVisible();
  expect(JSON.parse(first.storage.values.get(watchesKey('operator')) ?? '[]')).toContainEqual(
    expect.objectContaining({ unconfirmed: true, origin: 'fulfillment', stage: 'readback' }),
  );
});

it.each(['create', 'update'] as const)(
  'ends the acknowledged %s watch without holding the catalog when status access is lost',
  async (op) => {
    const { submit, storage, providerGet, poll } = setup(() => {
      throw new ConnectError('Access revoked.', Code.PermissionDenied);
    });
    const mutation = vi.fn(async () => undefined);
    await act(async () => expect(await submit({ ...widget, op }, mutation)).toBe('done'));
    await poll();
    expect(screen.getByText('Unable to confirm deployment status for Widget')).toBeVisible();
    expect(storage.values.has(watchesKey('operator'))).toBe(false);

    const next = vi.fn(async () => undefined);
    await act(async () =>
      expect(await submit({ ...widget, id: 'another', name: 'Another', origin: 'provider' }, next)).toBe('done'),
    );
    expect(providerGet).not.toHaveBeenCalled();
    expect(mutation).toHaveBeenCalledOnce();
    expect(next).toHaveBeenCalledOnce();
  },
);

it('holds an unverified deletion and rechecks it at its origin when another write is attempted', async () => {
  let canRead = false;
  const { submit, publicGet, providerGet, poll } = setup(() => {
    if (!canRead) throw new ConnectError('Access revoked.', Code.PermissionDenied);
    return undefined;
  });
  const remove = vi.fn(async () => undefined);
  await act(async () => expect(await submit({ ...widget, op: 'delete', version: 1 }, remove)).toBe('done'));
  await poll();
  expect(screen.getByText('Unable to reconcile model Widget')).toBeVisible();

  const next = vi.fn(async () => undefined);
  const another = { ...widget, id: 'another', name: 'Another' };
  canRead = true;
  await expect(submit(another, next)).rejects.toMatchObject({ code: Code.FailedPrecondition });
  expect(next).not.toHaveBeenCalled();
  await poll();
  expect(screen.getByText('Model Widget deleted')).toBeVisible();
  await act(async () => expect(await submit(another, next)).toBe('done'));
  expect(publicGet).toHaveBeenCalledTimes(2);
  expect(providerGet).not.toHaveBeenCalled();
  expect(remove).toHaveBeenCalledOnce();
  expect(next).toHaveBeenCalledOnce();
});

it('keeps an edit accepted while an old deployment is running and reports a later rollout failure', async () => {
  const running = { cluster: 'site-a', phase: ModelPhase.READY, deployment: ModelDeploymentState.RUNNING };
  const original = {
    id: 'widget',
    metadata: { version: 1 },
    status: { phase: ModelPhase.READY, clusters: [running] },
  };
  let status: MessageInitShape<typeof ModelSchema>['status'] = {
    phase: ModelPhase.PENDING,
    clusters: [{ ...running, phase: ModelPhase.PENDING }],
  };
  const { submit, storage, poll } = setup(() => ({ ...original, metadata: { version: 2 }, status }));
  const initialStatus = statusOf({ version: 1, model: toModelView(create(ModelSchema, original)) });

  await act(async () =>
    expect(await submit({ ...widget, op: 'update', version: 1, initialStatus }, async () => undefined)).toBe('done'),
  );
  await poll();
  expect(screen.getByText('Changes to model Widget accepted')).toBeVisible();
  expect(storage.values.has(watchesKey('operator'))).toBe(true);

  status = {
    phase: ModelPhase.FAILED,
    clusters: [{ ...running, phase: ModelPhase.FAILED, deployment: ModelDeploymentState.FAILED }],
  };
  await poll(READBACK_POLL_MS);
  expect(screen.getByText('Unable to roll out changes to model Widget')).toBeVisible();
  expect(storage.values.has(watchesKey('operator'))).toBe(false);
});

it('keeps the accepted notice after the edit watch ends without observing a rollout failure', async () => {
  const { submit, storage, poll } = setup(() => ({
    id: 'widget',
    metadata: { version: 2 },
    status: { phase: ModelPhase.READY },
  }));
  await act(async () => expect(await submit({ ...widget, op: 'update' }, async () => undefined)).toBe('done'));
  await poll(READY_MS);
  expect(screen.getByText('Changes to model Widget accepted')).toBeVisible();
  expect(storage.values.has(watchesKey('operator'))).toBe(false);
});

it('keeps one public rollout entry when an acknowledged edit supersedes a deployment watch', async () => {
  let phase = ModelPhase.PENDING;
  const { submit, publicGet, poll } = setup(() => ({
    id: 'widget',
    metadata: { version: 2 },
    status: { phase },
  }));
  await act(async () => expect(await submit(widget, async () => undefined)).toBe('done'));
  expect(screen.getByText('Model Widget accepted')).toBeVisible();
  await poll();
  await act(async () =>
    expect(
      await submit(
        { ...widget, op: 'update', version: 1, initialStatus: JSON.stringify(['Pending', undefined, []]) },
        async () => ({ version: 2 }),
        undefined,
        (answer) => answer.version,
      ),
    ).toBe('done'),
  );
  expect(screen.getAllByRole('listitem')).toHaveLength(1);
  expect(screen.getByText('Changes to model Widget accepted')).toBeVisible();
  await poll();
  phase = ModelPhase.READY;
  await poll(READBACK_POLL_MS);
  expect(screen.getAllByRole('listitem')).toHaveLength(1);
  expect(screen.getByText('Changes to model Widget accepted')).toBeVisible();
  expect(publicGet).toHaveBeenCalledTimes(3);
});
