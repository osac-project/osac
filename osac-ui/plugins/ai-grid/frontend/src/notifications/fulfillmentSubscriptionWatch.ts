import { fromJson, toJson } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { callUnaryMethod } from '@connectrpc/connect-query';
import { get } from '../gen-fulfillment/osac/public/v1/subscriptions_service-Subscriptions_connectquery';
import { SubscriptionsGetResponseSchema as PublicGetSchema } from '../gen-fulfillment/osac/public/v1/subscriptions_service_pb';
import {
  SubscriptionsGetResponseSchema,
  type SubscriptionsGetResponse,
} from '../gen/ai_grid/v1/subscriptions_service_pb';
import {
  readyConditionOf,
  subscriptionPhaseOf,
  SUBSCRIPTION_SAVED_TO_GIT,
} from '../pages/subscriptions/subscriptionText';
import { fulfillmentSubscriptionFields, holdsSent, type WriteFields } from './writeFields';
import { READBACK_MS, READY_MS, type SubscriptionStatusView } from './writeWatches';
import type { NotifyInput } from './useNotifications';
import type { WriteTarget } from './writeText';
import { getSubscriptionViewUrl } from '../utilities/maasGovernanceNavigation';

export const SUBSCRIPTION_NOTIFICATION_SOURCE = 'subscription-api';
export type FulfillmentSubscriptionStage = 'readback' | 'ready' | 'changes' | 'deleting';
export const acceptedSubscriptionStage = (target: WriteTarget): FulfillmentSubscriptionStage =>
  target.op === 'delete' ? 'deleting' : target.op === 'update' ? 'changes' : 'ready';

type PublicSubscriptionStatus = SubscriptionStatusView & {
  version: number;
  fields: WriteFields;
  deleting: boolean;
  registrations: { phase: string; message?: string }[];
};

const delivery = ({ object, authPolicies, modelRegistrations }: SubscriptionsGetResponse) => ({
  phase: (object && subscriptionPhaseOf(object)) ?? '',
  message: readyConditionOf(object?.status?.conditions).statusMessage,
  policies: authPolicies.map((policy) => ({
    id: policy.id,
    phase: policy.phase,
    message: readyConditionOf(policy.conditions).statusMessage,
  })),
  registrations: (object?.spec?.modelRefs ?? []).map((ref) => {
    const registration = modelRegistrations.find(
      (entry) => entry.name === ref.name && entry.namespace === ref.namespace,
    );
    return {
      phase: registration?.phase ?? '',
      message: readyConditionOf(registration?.conditions).statusMessage,
    };
  }),
});

export const readFulfillmentSubscriptionStatus = async (
  transport: Transport,
  id: string,
  signal?: AbortSignal,
): Promise<PublicSubscriptionStatus | undefined> => {
  try {
    const answer = await callUnaryMethod(transport, get, { id }, { signal });
    const { object } = answer;
    if (object?.id !== id || !object.metadata?.version || object.metadata.version < 0) {
      throw new ConnectError(`Fulfillment returned an invalid status for subscription ${id}.`, Code.DataLoss);
    }
    const info = fromJson(SubscriptionsGetResponseSchema, toJson(PublicGetSchema, answer), {
      ignoreUnknownFields: true,
    });
    return {
      version: object.metadata.version,
      fields: fulfillmentSubscriptionFields(object),
      deleting: !!object.metadata.deletionTimestamp,
      ...delivery(info),
    };
  } catch (error) {
    if (ConnectError.from(error).code === Code.NotFound) return undefined;
    throw error;
  }
};

type Notice = Pick<NotifyInput, 'title' | 'message' | 'actions' | 'variant'>;
type Decision =
  | { kind: 'wait'; notice?: Notice }
  | { kind: 'accepted' }
  | { kind: 'finished'; notice: Notice }
  | { kind: 'hold'; notice: Notice };

export const subscriptionNoticeAtOrigin = (notice: Notice): Notice => ({
  ...notice,
  actions: notice.actions?.map((action) => {
    const { pathname, search, hash } = new URL(action.to, 'https://console.invalid');
    const params = new URLSearchParams(search);
    params.set(SUBSCRIPTION_NOTIFICATION_SOURCE, 'fulfillment');
    return { ...action, to: `${pathname}?${params}${hash}` };
  }),
});

const notice = (target: WriteTarget, title: string, variant: Notice['variant'], message?: string): Notice => ({
  variant,
  title,
  message,
  actions: [
    target.op === 'delete'
      ? { title: 'Go to Subscriptions', to: '/subscriptions' }
      : { title: 'View subscription', to: getSubscriptionViewUrl(target.id, '/subscriptions') },
  ],
});

export const acceptedSubscriptionNotice = (target: WriteTarget) => {
  if (target.op === 'delete') {
    return notice(
      target,
      `Deletion requested for subscription ${target.name}`,
      'info',
      'Waiting for Fulfillment to remove the subscription.',
    );
  }
  return notice(
    target,
    target.op === 'update' ? `Changes to subscription ${target.name} saved` : `Subscription ${target.name} saved`,
    'info',
    'Waiting for subscription and policy status.',
  );
};

export const unverifiedSubscriptionNotice = (target: WriteTarget, message: string) =>
  notice(target, `Unable to confirm subscription ${target.name}`, 'warning', message);

const hold = (target: WriteTarget, message: string): Decision => ({
  kind: 'hold',
  notice: unverifiedSubscriptionNotice(target, message),
});
const finished = (notice: Notice): Decision => ({ kind: 'finished', notice });
const wait: Decision = { kind: 'wait' };

const deploymentStatus = (answer: Pick<PublicSubscriptionStatus, 'phase' | 'policies' | 'registrations'>) =>
  JSON.stringify([
    answer.phase,
    answer.policies.map(({ id, phase }) => [id, phase]),
    answer.registrations.map(({ phase }) => phase),
  ]);

export const subscriptionDeploymentStatus = (info: SubscriptionsGetResponse) => deploymentStatus(delivery(info));

export const evaluateFulfillmentSubscription = async (
  target: WriteTarget,
  stage: FulfillmentSubscriptionStage,
  since: number,
  now: number,
  read: () => Promise<PublicSubscriptionStatus | undefined>,
): Promise<Decision> => {
  const expired = now >= since + (stage === 'readback' ? READBACK_MS : READY_MS);
  let answer: PublicSubscriptionStatus | undefined;
  try {
    answer = await read();
  } catch (error) {
    const code = ConnectError.from(error).code;
    if (code === Code.PermissionDenied || code === Code.Unauthenticated) {
      return stage === 'readback' || stage === 'deleting'
        ? hold(target, 'Access to its Fulfillment status was lost. Check the operation before retrying.')
        : finished(
            unverifiedSubscriptionNotice(target, 'The write was saved, but access to its Fulfillment status was lost.'),
          );
    }
    if (!expired) return wait;
    if (stage === 'readback' || stage === 'deleting') {
      return hold(target, 'Fulfillment did not confirm the operation. Check the subscription before retrying.');
    }
    return finished(unverifiedSubscriptionNotice(target, 'Fulfillment did not report its readiness.'));
  }

  if (target.op === 'delete') {
    if (!answer) return finished(notice(target, `Subscription ${target.name} deleted`, 'success'));
    if (stage === 'readback' && answer.deleting) return { kind: 'accepted' };
    return expired
      ? hold(target, 'Fulfillment still shows this subscription. Check its status before retrying deletion.')
      : wait;
  }

  if (stage === 'readback') {
    const advanced =
      target.op === 'create' || (target.version !== undefined && (answer?.version ?? 0) > target.version);
    if (
      answer &&
      !answer.deleting &&
      advanced &&
      target.expected &&
      Object.keys(target.expected).length &&
      holdsSent(target.expected, answer.fields)
    )
      return { kind: 'accepted' };
    return expired
      ? hold(
          target,
          'Fulfillment did not return the expected subscription fields. Check the operation before retrying.',
        )
      : wait;
  }

  if (!answer || answer.deleting) {
    return finished(notice(target, `Subscription ${target.name} is no longer available`, 'warning'));
  }
  const newObservation =
    stage !== 'changes' || (target.initialStatus !== undefined && deploymentStatus(answer) !== target.initialStatus);
  if (!newObservation) {
    return expired
      ? finished(unverifiedSubscriptionNotice(target, 'Fulfillment did not report a status change after the edit.'))
      : wait;
  }

  const failed = [{ phase: answer.phase, message: answer.message }, ...answer.policies, ...answer.registrations].find(
    ({ phase }) => phase === 'Failed' || phase === 'Degraded',
  );
  if (failed && expired) {
    return finished(
      notice(
        target,
        `Subscription ${target.name} isn't active`,
        'warning',
        failed.message ?? 'Fulfillment reports a subscription, policy, or model registration failure.',
      ),
    );
  }
  const active =
    answer.phase === 'Active' &&
    answer.policies.length > 0 &&
    answer.policies.every(({ phase }) => phase === 'Active') &&
    answer.registrations.every(({ phase }) => phase === 'Ready' || phase === 'Active');
  if (active) {
    return finished(
      notice(
        target,
        stage === 'changes'
          ? `Subscription ${target.name} reports active access`
          : `Subscription ${target.name} is active`,
        'success',
        stage === 'changes'
          ? 'Check customer access to verify the changes are in effect.'
          : 'Fulfillment reports that the subscription and its authorization policies are active.',
      ),
    );
  }
  if (expired) {
    return finished(unverifiedSubscriptionNotice(target, 'Fulfillment did not report active access.'));
  }
  if (answer.phase === SUBSCRIPTION_SAVED_TO_GIT) {
    return {
      kind: 'wait',
      notice: notice(target, `Subscription ${target.name} saved to Git`, 'info', answer.message),
    };
  }
  return {
    kind: 'wait',
    notice: notice(
      target,
      `Subscription ${target.name} is pending`,
      'info',
      'Waiting for the subscription, its policies, and model registrations.',
    ),
  };
};
