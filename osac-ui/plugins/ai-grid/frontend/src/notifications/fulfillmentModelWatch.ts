import { Code, ConnectError } from '@connectrpc/connect';
import { type ReadAnswer, READBACK_MS, READY_MS, statusOf, watchChanges, watchReady } from './writeWatches';
import { NotificationResponseStatus } from './useNotificationWatcher';
import { holdsSent } from './writeFields';
import type { NotifyInput } from './useNotifications';
import { modelPath } from '../pages/models/modelUtils';
import type { WriteTarget } from './writeText';

export const MODEL_NOTIFICATION_SOURCE = 'model-api';
export type FulfillmentModelStage = 'readback' | 'ready' | 'changes' | 'deleting';
type Notice = Pick<NotifyInput, 'title' | 'message' | 'actions' | 'variant'>;

export const modelNoticeAtOrigin = (notice: Notice, origin: 'fulfillment' | 'provider'): Notice => ({
  ...notice,
  actions: notice.actions?.map((action) => {
    const { pathname, search, hash } = new URL(action.to, 'https://console.invalid');
    const params = new URLSearchParams(search);
    params.set(MODEL_NOTIFICATION_SOURCE, origin);
    return { ...action, to: `${pathname}?${params}${hash}` };
  }),
});

export const acceptedModelStage = (target: WriteTarget): FulfillmentModelStage =>
  target.op === 'delete' ? 'deleting' : target.op === 'update' ? 'changes' : 'ready';

const notice = (target: WriteTarget, title: string, variant: Notice['variant'], message?: string): Notice => ({
  title,
  variant,
  message,
  actions: [
    target.op === 'delete'
      ? { title: 'Go to Models', to: '/models' }
      : {
          title: 'View model',
          to: modelPath({ id: target.id }),
          ...(target.id === 'deploy' ? { modelView: true } : {}),
        },
  ],
});

export const acceptedModelNotice = (target: WriteTarget) =>
  target.op === 'delete'
    ? notice(target, `Deleting model ${target.name}`, 'info', 'Waiting for Fulfillment to remove the model.')
    : notice(
        target,
        target.op === 'update' ? `Changes to model ${target.name} accepted` : `Model ${target.name} accepted`,
        'info',
        target.op === 'update' ? 'Open the model to view deployment status.' : 'Waiting for deployment status.',
      );

export const unverifiedModelNotice = (target: WriteTarget, message: string) =>
  notice(target, `Unable to reconcile model ${target.name}`, 'warning', message);

type Decision =
  | { kind: 'wait'; notice?: Notice }
  | { kind: 'accepted' }
  | { kind: 'finished'; notice?: Notice }
  | { kind: 'hold'; notice: Notice };

const finished = (notice: Notice): Decision => ({ kind: 'finished', notice });
const hold = (target: WriteTarget, message: string): Decision => ({
  kind: 'hold',
  notice: unverifiedModelNotice(target, message),
});

export const evaluateFulfillmentModel = async (
  target: WriteTarget,
  stage: FulfillmentModelStage,
  since: number,
  now: number,
  read: () => Promise<ReadAnswer | undefined>,
): Promise<Decision> => {
  let answer: ReadAnswer | undefined;
  try {
    answer = await read();
  } catch (error) {
    const code = ConnectError.from(error).code;
    if (code === Code.PermissionDenied || code === Code.Unauthenticated) {
      if (stage === 'ready' || stage === 'changes') {
        return finished(
          notice(
            target,
            `Unable to confirm deployment status for ${target.name}`,
            'warning',
            'Access to its Fulfillment status was lost after the operation was accepted.',
          ),
        );
      }
      return hold(target, 'Access to its Fulfillment status was lost. Check the operation before retrying.');
    }
    const limit = stage === 'readback' ? READBACK_MS : READY_MS;
    if (now < since + limit) return { kind: 'wait' };
    if (stage === 'readback' || stage === 'deleting') {
      return hold(target, 'Fulfillment did not confirm the operation. Check the model before retrying.');
    }
    return finished(notice(target, `Unable to confirm deployment status for ${target.name}`, 'warning'));
  }

  // A delete response acknowledges the request. Only a public NotFound confirms removal.
  if (target.op === 'delete') {
    if (!answer) return finished(notice(target, `Model ${target.name} deleted`, 'success'));
    if (stage === 'readback' && answer.deleting) return { kind: 'accepted' };
    if (now >= since + READY_MS) return hold(target, 'Fulfillment has not confirmed that the model was removed.');
    return { kind: 'wait' };
  }

  if (stage === 'readback') {
    const advanced =
      target.op === 'create' || (target.version !== undefined && (answer?.version ?? 0) > target.version);
    if (
      answer &&
      advanced &&
      target.expected &&
      Object.keys(target.expected).length &&
      holdsSent(target.expected, answer.fields)
    )
      return { kind: 'accepted' };
    if (now < since + READBACK_MS) return { kind: 'wait' };
    return hold(
      target,
      'Fulfillment did not return the expected model configuration. Check the operation before retrying.',
    );
  }

  const model = answer?.model;
  if (!model) return finished(notice(target, `Model ${target.name} is no longer available`, 'warning'));

  if (stage === 'changes') {
    const changes = await watchChanges(
      target,
      since,
      async () => answer,
      () => now,
      target.initialStatus,
    );
    if (changes.status === NotificationResponseStatus.ERROR) {
      return finished(notice(target, changes.title, 'danger', changes.message));
    }
    if (model.state === 'Failed' && target.initialStatus !== undefined && statusOf(answer) !== target.initialStatus) {
      return finished(
        notice(target, `Model ${target.name} reports a deployment failure`, 'danger', model.statusMessage),
      );
    }
    return changes.status === NotificationResponseStatus.REPOLL ? { kind: 'wait' } : { kind: 'finished' };
  }

  const readiness = await watchReady(
    target,
    since,
    async () => answer,
    () => now,
  );
  if (
    readiness.status === NotificationResponseStatus.ERROR ||
    (readiness.status === NotificationResponseStatus.WARNING && now < since + READY_MS)
  ) {
    return finished(
      notice(
        target,
        readiness.title,
        readiness.status === NotificationResponseStatus.ERROR ? 'danger' : 'warning',
        readiness.message,
      ),
    );
  }
  if (readiness.status === NotificationResponseStatus.SUCCESS && model.phase !== 'Partially ready') {
    return finished(notice(target, readiness.title, 'success'));
  }
  if (model.state === 'Failed') {
    return finished(notice(target, `Model ${target.name} reports a deployment failure`, 'danger', model.statusMessage));
  }
  if (model.phase === 'Partially ready' || model.state === 'Partially ready') {
    const partial = notice(target, `Model ${target.name} is partially ready`, 'info');
    return now >= since + READY_MS ? finished({ ...partial, variant: 'warning' }) : { kind: 'wait', notice: partial };
  }
  if (now >= since + READY_MS) {
    return finished(notice(target, `Unable to confirm deployment status for ${target.name}`, 'warning'));
  }
  if (model.phase === 'Saved to Git' || model.state === 'Saved to Git') {
    return { kind: 'wait', notice: notice(target, `Model ${target.name} saved to Git`, 'info') };
  }
  if (
    model.state === 'Syncing' ||
    model.state === 'Synced' ||
    model.state === 'Starting' ||
    model.clusters.some((cluster) => cluster.state === 'Syncing' || cluster.sync === 'Out of sync')
  ) {
    return { kind: 'wait', notice: notice(target, `Model ${target.name} is syncing`, 'info') };
  }
  return { kind: 'wait' };
};
