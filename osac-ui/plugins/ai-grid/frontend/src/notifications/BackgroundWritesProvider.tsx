// Writes that may outlast their form. The backend commits Models and Subscriptions to a Git
// repository, which takes seconds and on a slow day longer than the BFF waits. A form waits briefly
// for the answer; past that it leaves as on success and the write goes on here, at the app root:
// its answer, or when the answer is lost, a read-back of the object, becomes a notification. Each
// model deployed is then watched until it is ready, and each subscription created until it is
// active; each model or subscription edited while its changes are applied. A cluster's write, which
// the backend answers at once, goes through the page itself (followWrite); each cluster added to AI
// Grid, or given a role, is then watched until it is provisioned, and each one removed until it has
// left. The watches are kept in the tab's session storage under the signed-in user, so a reload
// resumes them; they are never shared with another tab, user or admin.
import { useCallback, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { createConnectQueryKey, createQueryOptions, useTransport } from '@connectrpc/connect-query';
import { isCancelledError, useQueryClient } from '@tanstack/react-query';
import { describeError } from '../api/connect/errors';
import { Clusters } from '../gen/ai_grid/v1/clusters_service_pb';
import { get as getCluster } from '../gen/ai_grid/v1/clusters_service-Clusters_connectquery';
import { Models } from '../gen/ai_grid/v1/models_service_pb';
import { get as getModel } from '../gen/ai_grid/v1/models_service-Models_connectquery';
import { fromJsonString } from '@bufbuild/protobuf';
import { callUnaryMethod } from '@connectrpc/connect-query';
import { Subscriptions, SubscriptionsCreateRequestSchema } from '../gen/ai_grid/v1/subscriptions_service_pb';
import { create as createSubscription } from '../gen/ai_grid/v1/subscriptions_service-Subscriptions_connectquery';
import { get as getSubscription } from '../gen/ai_grid/v1/subscriptions_service-Subscriptions_connectquery';
import { fulfillmentClustersKey, getSpoke } from '../pages/clusters/fulfillmentClusters';
import { noteUserAction } from '../pages/clusters/useClusters';
import { get as getFulfillmentModel } from '../gen-fulfillment/osac/public/v1/models_service-Models_connectquery';
import { Models as FulfillmentModels } from '../gen-fulfillment/osac/public/v1/models_service_pb';
import { FULFILLMENT_MODEL_CATALOG_KEY } from '../pages/models/modelReadTransport';
import { toModelView } from '../pages/models/modelView';
import { readyConditionOf } from '../pages/subscriptions/subscriptionText';
import type { GetStorage } from '../utilities/signInAgain';
import { isObject, readRecords, removeRecords, writeRecords } from './sessionRecords';
import { draftsKey, watchesKey } from './storageKeys';
import { isUnknownFulfillmentOutcome, isUnknownOutcome } from './unknownOutcome';
import {
  BackgroundWritesContext,
  type BackgroundWritesValue,
  type UnconfirmedWrite,
  type WriteDraft,
} from './useBackgroundWrites';
import { useNotifications } from './useNotifications';
import { NotificationResponseStatus, useNotificationWatcher } from './useNotificationWatcher';
import { Subscriptions as FulfillmentSubscriptions } from '../gen-fulfillment/osac/public/v1/subscriptions_service_pb';
import { FULFILLMENT_SUBSCRIPTION_CATALOG_KEY } from '../pages/subscriptions/subscriptionReadTransport';
import {
  acceptedModelNotice,
  acceptedModelStage,
  evaluateFulfillmentModel,
  modelNoticeAtOrigin,
  unverifiedModelNotice,
  type FulfillmentModelStage,
} from './fulfillmentModelWatch';
import {
  acceptedSubscriptionNotice,
  acceptedSubscriptionStage,
  evaluateFulfillmentSubscription,
  readFulfillmentSubscriptionStatus,
  subscriptionNoticeAtOrigin,
  unverifiedSubscriptionNotice,
} from './fulfillmentSubscriptionWatch';
import { fulfillmentModelFields, modelFields, subscriptionFields } from './writeFields';
import {
  failedText,
  pendingText,
  succeededText,
  unconfirmedWriteBlock,
  type WriteSubject,
  type WriteTarget,
} from './writeText';
import {
  CLUSTER_POLL_MS,
  READBACK_MS,
  READBACK_POLL_MS,
  READY_MS,
  READY_POLL_MS,
  nextHistory,
  readBack,
  retryCreate,
  statusOf,
  watchActive,
  watchChanges,
  watchCluster,
  watchSpoke,
  watchReady,
  watchSubscriptionChanges,
  type ReadAnswer,
  type ReadObject,
  type ResendCreate,
  type StatusHistory,
  type Verdict,
} from './writeWatches';

/**
 * How long a form waits for a write's answer before the notification center takes it over. Long
 * enough for every answer the backend gives without touching Git (a field it refuses, a conflict,
 * a name already taken: well under a second), so those still show on the form; short enough that
 * nobody watches a spinning button and wonders whether their connection broke. Not a test timeout:
 * tests give the provider a wait they end themselves (formWait).
 */
export const FORM_WAIT_MS = 3_000;

const defaultFormWait = (signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, FORM_WAIT_MS);
    signal.addEventListener('abort', () => clearTimeout(timer), { once: true });
  });

/**
 * A watch as kept in storage. `sent`: the write's request is out, kept before it was sent; a write
 * whose answer this page no longer awaits (a reload) is read back. `readback`: confirming a write
 * whose answer was lost. `ready`: a deployed model until it is ready (watchReady), a created
 * subscription until it is active (watchActive), a cluster until it is provisioned or has left AI
 * Grid (watchCluster). `changes`: an edited model while its changes roll out (watchChanges), an
 * edited subscription while they are applied (watchSubscriptionChanges).
 * `notificationId` is the write's in-progress entry, which its outcome replaces. `status`: a status
 * watch's last seen status (statusOf), so a reload still tells a change from none. `empties`,
 * `lastVerdict` and `lastMessage`: a subscription or cluster watch's history (StatusHistory), so a
 * reload goes on counting.
 * `edit`: on a `ready` watch, the latest edit of the object made while it ran (its name and when it
 * landed), whose name the watch's outcome uses (a rename), and which the watch goes on following as
 * a `changes` watch once it ends, until that edit's own READY_MS has run out.
 */
type WatchRecord = WriteTarget & {
  key: string;
  stage: 'sent' | FulfillmentModelStage;
  since: number;
  reconciliationSince?: number;
  notificationId?: string;
  unconfirmed?: boolean;
  status?: string;
  empties?: number;
  lastVerdict?: Verdict;
  lastMessage?: string;
  edit?: { name: string; since: number };
};

/**
 * The id of a watch's outcome in the notification center when it has no in-progress entry to
 * replace: the same for every run of the watch (its kind, stage, object and start), so an outcome
 * reached again after a reload replaces the first rather than adding a second.
 */
const outcomeId = (record: WatchRecord) =>
  record.origin === 'fulfillment'
    ? `watch:fulfillment:${record.subject}:${record.stage}:${record.id}:${record.since}`
    : `watch:${record.subject}:${record.stage}:${record.id}:${record.since}`;

const outcomeVariants = {
  [NotificationResponseStatus.SUCCESS]: 'success',
  [NotificationResponseStatus.ERROR]: 'danger',
  [NotificationResponseStatus.WARNING]: 'warning',
} as const;

/**
 * The write as it landed: under the id the backend answered with, when that differs from the one
 * requested (a subscription's name with the backend's suffix). Its name, what the pages show, stays.
 */
const landedAs = (target: WriteTarget, id: string | undefined): WriteTarget =>
  id && id !== target.id ? { ...target, id } : target;

/** The write a record follows, without the record's own bookkeeping. */
const targetOf = ({
  origin,
  initialStatus,
  subject,
  op,
  id,
  name,
  version,
  expected,
  clusters,
  organization,
  role,
  resend,
}: WatchRecord): WriteTarget => ({
  origin: origin ?? 'provider',
  ...(initialStatus === undefined ? {} : { initialStatus }),
  subject,
  op,
  id,
  name,
  ...(version === undefined ? {} : { version }),
  ...(expected ? { expected } : {}),
  ...(clusters ? { clusters } : {}),
  ...(organization ? { organization } : {}),
  ...(role ? { role } : {}),
  ...(resend ? { resend } : {}),
});

const historyOf = (record: WatchRecord): StatusHistory => ({
  empties: record.empties ?? 0,
  ...(record.lastVerdict ? { last: record.lastVerdict } : {}),
  ...(record.lastMessage ? { message: record.lastMessage } : {}),
});

/** The watches that follow an object's status after its write landed. */
const statusStages: ReadonlySet<WatchRecord['stage']> = new Set(['ready', 'changes']);
const isHeldWrite = (record: WatchRecord) =>
  record.unconfirmed &&
  !(record.origin === 'fulfillment' && record.subject !== 'cluster' && statusStages.has(record.stage));

const isFields = (value: unknown) => isObject(value) && Object.values(value).every((v) => typeof v === 'string');

const isRecord = (value: unknown): value is WatchRecord =>
  isObject(value) &&
  typeof value.key === 'string' &&
  typeof value.id === 'string' &&
  typeof value.name === 'string' &&
  (value.origin === undefined || value.origin === 'provider' || value.origin === 'fulfillment') &&
  typeof value.since === 'number' &&
  Number.isFinite(value.since) &&
  (value.reconciliationSince === undefined ||
    (typeof value.reconciliationSince === 'number' && Number.isFinite(value.reconciliationSince))) &&
  (value.version === undefined || typeof value.version === 'number') &&
  (value.initialStatus === undefined || typeof value.initialStatus === 'string') &&
  (value.expected === undefined || isFields(value.expected)) &&
  (value.notificationId === undefined || typeof value.notificationId === 'string') &&
  (value.unconfirmed === undefined || typeof value.unconfirmed === 'boolean') &&
  (value.status === undefined || typeof value.status === 'string') &&
  (value.organization === undefined || typeof value.organization === 'string') &&
  (value.resend === undefined || typeof value.resend === 'string') &&
  (value.empties === undefined ||
    (typeof value.empties === 'number' && Number.isInteger(value.empties) && value.empties >= 0)) &&
  (value.lastVerdict === undefined ||
    value.lastVerdict === 'active' ||
    value.lastVerdict === 'policy' ||
    value.lastVerdict === 'subscription' ||
    value.lastVerdict === 'policyDegraded' ||
    value.lastVerdict === 'subscriptionDegraded' ||
    value.lastVerdict === 'provisioned' ||
    value.lastVerdict === 'provisioning') &&
  (value.lastMessage === undefined || typeof value.lastMessage === 'string') &&
  (value.edit === undefined ||
    (isObject(value.edit) &&
      typeof value.edit.name === 'string' &&
      typeof value.edit.since === 'number' &&
      Number.isFinite(value.edit.since))) &&
  (value.clusters === undefined ||
    (Array.isArray(value.clusters) && value.clusters.every((c) => typeof c === 'string'))) &&
  (value.role === undefined || value.role === 'ingress' || value.role === 'inference' || value.role === 'combined') &&
  (value.stage === 'sent' ||
    value.stage === 'readback' ||
    value.stage === 'ready' ||
    value.stage === 'changes' ||
    (value.stage === 'deleting' &&
      value.origin === 'fulfillment' &&
      value.subject !== 'cluster' &&
      value.op === 'delete')) &&
  // A Git write's, or a cluster's: the page sends a cluster's write itself, so its only stage is
  // the status watch that follows it (followWrite).
  ((value.subject === 'model' || value.subject === 'subscription') &&
  (value.op === 'create' || value.op === 'update' || value.op === 'delete')
    ? true
    : value.subject === 'cluster' &&
      (value.op === 'add' || value.op === 'update' || value.op === 'remove') &&
      (value.stage === 'ready' ||
        (value.origin === 'fulfillment' &&
          (value.op === 'add' || value.op === 'update') &&
          (value.stage === 'sent' || value.stage === 'readback'))));

/**
 * A watch's read through the query cache, where it joins a fetch of the same query already in
 * flight. A page that refetches that query meanwhile (its own reload after the write, which runs
 * right after the watch's first read starts) cancels the fetch in flight, and the read would fail
 * with a CancelledError that says nothing about the object: the watch would wait a whole poll to
 * read it again. So a cancelled read joins the newer fetch instead, a few times at most.
 */
const fetchLatest = async <T,>(fetch: () => Promise<T>, signal: AbortSignal): Promise<T> => {
  for (let attempt = 1; ; attempt += 1) {
    signal.throwIfAborted();
    try {
      return await fetch();
    } catch (err) {
      if (!isCancelledError(err) || attempt >= 3) throw err;
    }
  }
};

/** The refused creates whose input the tab keeps, newest last. */
const MAX_DRAFTS = 10;

const isDraft = (value: unknown): value is WriteDraft =>
  isObject(value) &&
  typeof value.key === 'string' &&
  (value.subject === 'model' || value.subject === 'subscription') &&
  (value.origin === undefined || value.origin === 'provider' || value.origin === 'fulfillment') &&
  typeof value.error === 'string' &&
  value.values !== undefined;

let counter = 0;
const newKey = () => `${Date.now().toString(36)}-${(counter++).toString(36)}`;

type Props = {
  children: React.ReactNode;
  storage: GetStorage;
  /**
   * The signed-in user, whose watches these are: storage is read and kept only once it is known,
   * and when it changes the previous user's watches stop and leave the tab.
   */
  owner?: string;
  fulfillmentStatusTransport?: Transport;
  fulfillmentTransport?: Transport;
  recoveryPolicy?: {
    canReplayCreate: (subject: WriteSubject) => boolean | undefined;
    canRecordVerifiedOutcome: (subject: WriteSubject) => boolean;
  };
  /** Resolves when the form has waited long enough (FORM_WAIT_MS); a test ends it itself. */
  formWait?: (signal: AbortSignal) => Promise<void>;
  /** For tests. */
  now?: () => number;
};

export const BackgroundWritesProvider: React.FC<Props> = ({
  children,
  storage,
  owner,
  fulfillmentTransport,
  recoveryPolicy,
  fulfillmentStatusTransport,
  formWait = defaultFormWait,
  now = Date.now,
}) => {
  const transport = useTransport();
  const queryClient = useQueryClient();
  const { notify } = useNotifications();
  const { registerNotification, unregisterNotification } = useNotificationWatcher();
  // Every watch this provider holds, in memory; storage only mirrors it for a reload.
  const records = useRef<WatchRecord[]>([]);
  // The user the records belong to, as the effect below last saw it.
  const ownerRef = useRef<string>(undefined);
  const mounted = useRef(false);
  // Moves on when the user changes, so a write the previous user started reports nothing.
  const generation = useRef(0);
  // The watches registered with the watcher, and the writes whose answer this page still awaits.
  // Sets that live as long as the provider, so an effect's cleanup reads the same ones.
  const registered = useRef(new Set<string>());
  // Each status watch's last seen status (statusOf), to refresh the pages only on a change.
  const lastStatus = useRef(new Map<string, string>());
  const inFlight = useRef(new Set<string>());
  const [unconfirmedWrites, setUnconfirmedWrites] = useState<UnconfirmedWrite[]>([]);

  const save = useCallback(() => {
    if (ownerRef.current !== undefined) writeRecords(storage, watchesKey(ownerRef.current), records.current);
    if (recoveryPolicy) {
      const held = records.current.filter(isHeldWrite);
      setUnconfirmedWrites((previous) =>
        held.length === previous.length && held.every((record, index) => record.key === previous[index].key)
          ? previous
          : held.map(({ key, id, name, subject, op, version, since, origin }) => ({
              key,
              id,
              name,
              subject,
              op,
              version,
              since,
              origin: origin ?? 'provider',
            })),
      );
    }
  }, [storage, recoveryPolicy]);
  const drop = useCallback(
    (key: string) => {
      records.current = records.current.filter((r) => r.key !== key);
      save();
    },
    [save],
  );
  const keep = useCallback(
    (record: WatchRecord) => {
      records.current = [...records.current.filter((r) => r.key !== record.key), record];
      save();
    },
    [save],
  );

  // What refused creates submitted, newest last, so the form reopens with them (draftOf); in memory
  // and mirrored to the tab's storage under the user, like the watches.
  const drafts = useRef<WriteDraft[]>([]);
  const keepDraft = useCallback(
    (draft: WriteDraft) => {
      drafts.current = [...drafts.current.filter((d) => d.key !== draft.key), draft].slice(-MAX_DRAFTS);
      if (ownerRef.current !== undefined) writeRecords(storage, draftsKey(ownerRef.current), drafts.current);
    },
    [storage],
  );

  // Reads go through the query cache, so a watch and a page showing the same object share them.
  const read = useCallback(
    async (
      subject: WriteSubject,
      id: string,
      signal: AbortSignal,
      origin?: WriteTarget['origin'],
    ): Promise<ReadAnswer | undefined> => {
      try {
        if (origin === 'fulfillment') {
          if (subject !== 'cluster' || !fulfillmentTransport) {
            throw new ConnectError('Fulfillment verification is unavailable.', Code.FailedPrecondition);
          }
          const spoke = await getSpoke(fulfillmentTransport, id, signal);
          return {
            version: spoke.version,
            fields: spoke.labels,
            cluster: { member: spoke.aiGridEnabled, provisioning: spoke.registration?.provisioning ?? '' },
            spoke: {
              observed: spoke.registration?.observedLabels,
              labels: spoke.labels,
              condition: spoke.registration?.reconciliation,
            },
          };
        }
        if (subject === 'cluster') {
          const { object } = await fetchLatest(
            () =>
              queryClient.fetchQuery({
                ...createQueryOptions(getCluster, { id }, { transport }),
                staleTime: 0,
                retry: false,
              }),
            signal,
          );
          return (
            object && {
              version: object.metadata?.version ?? 0,
              cluster: {
                member: object.status?.aiGridMember ?? false,
                provisioning: object.status?.provisioning.trim() ?? '',
              },
            }
          );
        }
        if (subject === 'model') {
          const { object } = await fetchLatest(
            () =>
              queryClient.fetchQuery({
                ...createQueryOptions(getModel, { id }, { transport }),
                staleTime: 0,
                retry: false,
              }),
            signal,
          );
          if (object?.id !== id) throw new ConnectError(`Invalid provider response for model ${id}.`, Code.DataLoss);
          return {
            version: object.metadata?.version ?? 0,
            fields: modelFields(object),
            model: toModelView(object),
          };
        }
        const { object, authPolicies } = await fetchLatest(
          () =>
            queryClient.fetchQuery({
              ...createQueryOptions(getSubscription, { id }, { transport }),
              staleTime: 0,
              retry: false,
            }),
          signal,
        );
        if (object?.id !== id) {
          throw new ConnectError(`Invalid provider response for subscription ${id}.`, Code.DataLoss);
        }
        return {
          version: object.metadata?.version ?? 0,
          fields: subscriptionFields(object),
          subscription: {
            phase: object.status?.phase.trim() ?? '',
            message: readyConditionOf(object.status?.conditions).statusMessage?.trim() || undefined,
            policies: authPolicies.map((p) => ({
              id: p.id,
              phase: p.phase.trim(),
              message: readyConditionOf(p.conditions).statusMessage?.trim() || undefined,
            })),
          },
        };
      } catch (err) {
        if (ConnectError.from(err).code === Code.NotFound) return undefined;
        throw err;
      }
    },
    [queryClient, transport, fulfillmentTransport],
  );

  // A lost create's retry with its request_token (retryCreate).
  const resend = useCallback<ResendCreate>(
    async (request) =>
      (await callUnaryMethod(transport, createSubscription, fromJsonString(SubscriptionsCreateRequestSchema, request)))
        .object?.id,
    [transport],
  );

  const { startWatch, landed } = useMemo(() => {
    function refreshFulfillment(subject: WriteSubject) {
      const isModel = subject === 'model';
      void queryClient.invalidateQueries({
        queryKey: isModel ? FULFILLMENT_MODEL_CATALOG_KEY : FULFILLMENT_SUBSCRIPTION_CATALOG_KEY,
      });
      void queryClient.invalidateQueries({
        queryKey: isModel
          ? createConnectQueryKey({ schema: FulfillmentModels, cardinality: undefined })
          : createConnectQueryKey({ schema: FulfillmentSubscriptions, cardinality: undefined }),
      });
    }

    function retireEarlierFulfillmentWatches(target: WriteTarget, keepKey?: string) {
      const earlier = records.current.filter(
        (record) =>
          record.origin === 'fulfillment' &&
          record.subject === target.subject &&
          record.id === target.id &&
          record.key !== keepKey,
      );
      for (const record of earlier) {
        unregisterNotification(record.key);
        registered.current.delete(record.key);
        drop(record.key);
      }
      return earlier.at(-1)?.notificationId;
    }

    function startFulfillmentWatch(record: WatchRecord) {
      const target = targetOf(record);
      const id = record.notificationId ?? outcomeId(record);
      const publicTransport = fulfillmentStatusTransport;
      const isModel = record.subject === 'model';
      const atOrigin = isModel
        ? (notice: ReturnType<typeof acceptedModelNotice>) => modelNoticeAtOrigin(notice, 'fulfillment')
        : subscriptionNoticeAtOrigin;
      const acceptedNotice = isModel ? acceptedModelNotice : acceptedSubscriptionNotice;
      const acceptedStage = isModel ? acceptedModelStage : acceptedSubscriptionStage;
      const unverifiedNotice = isModel ? unverifiedModelNotice : unverifiedSubscriptionNotice;
      if (!publicTransport) {
        notify({ id, ...atOrigin(unverifiedNotice(target, 'Fulfillment is unavailable for verification.')) });
        return;
      }
      let current = { ...record, notificationId: id };
      registered.current.add(record.key);
      registerNotification({
        id: record.key,
        callbackDelay: READBACK_POLL_MS,
        callback: async (signal) => {
          const stage = current.stage === 'sent' ? 'readback' : current.stage;
          const decision = isModel
            ? await evaluateFulfillmentModel(target, stage, current.since, now(), async () => {
                try {
                  const { object } = await callUnaryMethod(
                    publicTransport,
                    getFulfillmentModel,
                    { id: target.id },
                    { signal },
                  );
                  if (object?.id !== target.id || !object.metadata?.version) {
                    throw new ConnectError('Fulfillment returned an unexpected model.', Code.DataLoss);
                  }
                  return {
                    version: object.metadata.version,
                    deleting: object.metadata.deletionTimestamp !== undefined,
                    fields: stage === 'readback' && target.expected ? await fulfillmentModelFields(object) : undefined,
                    model: toModelView(object),
                  };
                } catch (error) {
                  if (ConnectError.from(error).code === Code.NotFound) return undefined;
                  throw error;
                }
              })
            : await evaluateFulfillmentSubscription(target, stage, current.since, now(), () =>
                readFulfillmentSubscriptionStatus(publicTransport, target.id, signal),
              );
          if (signal.aborted) return { status: NotificationResponseStatus.STOP };

          if (decision.kind === 'accepted') {
            retireEarlierFulfillmentWatches(target, current.key);
            const progress = acceptedNotice(target);
            current = {
              ...current,
              stage: acceptedStage(target),
              since: now(),
              unconfirmed: undefined,
              status: progress.title,
            };
            keep(current);
            notify({ id, ...atOrigin(progress) });
            refreshFulfillment(record.subject);
            return { status: NotificationResponseStatus.REPOLL };
          }
          if (decision.kind === 'wait') {
            if (decision.notice && current.status !== decision.notice.title) {
              current = { ...current, status: decision.notice.title };
              keep(current);
              notify({ id, ...atOrigin(decision.notice) });
              refreshFulfillment(record.subject);
            }
            return { status: NotificationResponseStatus.REPOLL };
          }

          if (decision.notice) notify({ id, ...atOrigin(decision.notice) });
          registered.current.delete(current.key);
          refreshFulfillment(record.subject);
          if (decision.kind === 'hold') keep({ ...current, unconfirmed: true });
          else drop(current.key);
          return { status: NotificationResponseStatus.STOP };
        },
      });
    }

    /**
     * A watch registered with the watcher; a final answer drops its record, unless the console
     * unmounted meanwhile (a reload), which leaves it for the next page to resume.
     */
    function startWatchFn(record: WatchRecord) {
      keep({ ...record, origin: record.origin ?? 'provider' });
      if (record.origin === 'fulfillment') {
        if (record.subject !== 'cluster') {
          startFulfillmentWatch(record);
          return;
        }
      }
      if (record.origin === 'fulfillment' && !fulfillmentTransport) {
        notify({
          id: record.notificationId ?? outcomeId(record),
          variant: 'warning',
          title: `Unable to reconcile ${record.subject} ${record.name}`,
          message: 'The Fulfillment API could not be used to verify this operation. Contact your hub administrator.',
        });
        return;
      }
      const { key, stage, since, notificationId, status: kept } = record;
      const followsStatus = statusStages.has(stage);
      const isModel = record.subject === 'model';
      const isCluster = record.subject === 'cluster';
      registered.current.add(key);
      if (kept !== undefined) lastStatus.current.set(key, kept);
      // The subscription or cluster watch's history, as its record has it (a reload goes on from it).
      let history = historyOf(record);
      registerNotification({
        id: key,
        notificationId,
        callbackDelay: isCluster ? CLUSTER_POLL_MS : followsStatus ? READY_POLL_MS : READBACK_POLL_MS,
        callback: async (signal) => {
          // The write this watch follows, under the name of the latest edit made while it runs
          // (`edit`, which a rename changes): its outcome names the object as the pages show it.
          const latestEdit = records.current.find((r) => r.key === key)?.edit;
          const target = { ...targetOf(record), ...(latestEdit ? { name: latestEdit.name } : {}) };
          // What this poll read, to tell whether the object changed since the last one, or that the
          // read failed.
          const seen: { answered: boolean; failed: boolean; answer?: ReadAnswer } = { answered: false, failed: false };
          const observe: ReadObject = async (subject, id) => {
            let answer: ReadAnswer | undefined;
            try {
              answer = await read(subject, id, signal, record.origin);
            } catch (err) {
              seen.failed = true;
              throw err;
            }
            seen.answered = true;
            seen.answer = answer;
            return answer;
          };
          const before = lastStatus.current.get(key);
          // A create retried with its request_token lands under the id the backend answers with.
          let landedAs: WriteTarget = target;
          const { resend: request } = target;
          const tokenizedCreate =
            !followsStatus && request !== undefined && target.op === 'create' && !record.unconfirmed;
          const replay = recoveryPolicy ? recoveryPolicy.canReplayCreate(target.subject) : true;
          // Routing must distinguish a paused create from an unresolved configuration.
          if (tokenizedCreate && replay === undefined) return { status: NotificationResponseStatus.REPOLL };
          const response =
            isCluster && followsStatus
              ? target.origin === 'fulfillment'
                ? await watchSpoke(target, since, observe, now, record.reconciliationSince)
                : await watchCluster(target, since, observe, now, history)
              : stage === 'ready'
                ? isModel
                  ? await watchReady(target, since, observe, now)
                  : await watchActive(target, since, observe, now, history)
                : stage === 'changes'
                  ? isModel
                    ? await watchChanges(target, since, observe, now, before)
                    : await watchSubscriptionChanges(target, since, observe, now, history)
                  : tokenizedCreate && replay && (!recoveryPolicy || now() < since + READBACK_MS)
                    ? await retryCreate({ ...target, resend: request }, since, resend, now).then((r) => {
                        if (r.landed) landedAs = r.landed;
                        return r.response;
                      })
                    : await readBack(target, since, observe, now);
          if (signal.aborted) return response;
          const final = response.status !== NotificationResponseStatus.REPOLL;
          // A status watch that sees the object's status change (a model's phase or any cluster's,
          // a subscription's phase or its policy's) has every page showing objects of its kind
          // refetch at once, rather than on its next poll; so does any watch that ends. A poll that
          // sees no change refetches nothing. A failed read leaves the status as it was, and ends a
          // run of empty reads (nextHistory).
          let changed = false;
          if (followsStatus && (seen.answered || seen.failed)) {
            const status = seen.answered ? statusOf(seen.answer) : before;
            const nextStatusHistory = nextHistory(history, seen.answered ? seen.answer : 'failed');
            changed = before !== undefined && before !== status;
            if (status !== undefined) lastStatus.current.set(key, status);
            const historyMoved =
              nextStatusHistory.empties !== history.empties ||
              nextStatusHistory.last !== history.last ||
              nextStatusHistory.message !== history.message;
            history = nextStatusHistory;
            if (!final && (status !== before || historyMoved)) {
              keep({
                ...(records.current.find((r) => r.key === key) ?? record),
                ...(status === undefined ? {} : { status }),
                empties: history.empties,
                ...(history.last ? { lastVerdict: history.last } : {}),
                lastMessage: history.message,
              });
            }
          }
          if (final || changed) refreshFn(target);
          if (final) {
            // The outcome goes to the notification center, which keeps it in storage at once,
            // before the watch's record goes: a reload in between resumes the watch, which comes to
            // the same outcome and replaces this entry (the same id), rather than losing both. The
            // watcher is then told to stop, so it raises nothing of its own.
            if (response.status !== NotificationResponseStatus.STOP) {
              notify({
                id: notificationId ?? outcomeId(record),
                variant: outcomeVariants[response.status],
                title: response.title,
                message: response.message,
                actions: response.actions,
              });
            }
            const current = records.current.find((r) => r.key === key) ?? record;
            const seenStatus = lastStatus.current.get(key);
            lastStatus.current.delete(key);
            registered.current.delete(key);
            // A create's watch that reached its own end (ready or active, failed, or out of time)
            // while an edit made meanwhile still has time goes on following the object for that
            // edit, silently, until the edit's READY_MS runs out. A watch that stopped (the object is
            // gone, or no status) has nothing to follow.
            const edit = current.edit;
            if (
              stage === 'ready' &&
              response.status !== NotificationResponseStatus.STOP &&
              edit &&
              now() < edit.since + READY_MS
            ) {
              startWatchFn({
                ...targetOf(current),
                op: 'update',
                name: edit.name,
                key: newKey(),
                stage: 'changes',
                since: edit.since,
                ...(seenStatus === undefined ? {} : { status: seenStatus }),
                empties: history.empties,
                ...(history.last ? { lastVerdict: history.last } : {}),
                lastMessage: history.message,
              });
            }
            if (recoveryPolicy && !followsStatus && response.status !== NotificationResponseStatus.SUCCESS) {
              keep({ ...current, unconfirmed: true });
            } else {
              drop(key);
            }
            if (response.status === NotificationResponseStatus.SUCCESS && !followsStatus) {
              landedFn(landedAs);
            }
            return { status: NotificationResponseStatus.STOP };
          }
          return response;
        },
      });
    }
    /**
     * A write that landed: the pages refetch, and the object's status is followed. One watch per
     * model and per subscription, so nothing is said twice:
     * - a deploy is watched until the model is ready, a create until the subscription is active,
     *   replacing any earlier watch of the id (an object deleted and created again within the
     *   first's 30 minutes);
     * - an edit is watched while its changes are applied (watchChanges, watchSubscriptionChanges:
     *   never "ready" or "active", as the status doesn't say which version it describes),
     *   replacing the previous edit's watch; while a create's readiness watch of the object still
     *   runs, that one goes on as the one watch, as it follows the same status (and, for a model,
     *   reports the same failures), and records the edit: when it ends, it goes on as the edit's
     *   watch until the edit's own 30 minutes run out;
     * - a delete stops the object's watches at once.
     *
     * One watch per cluster too: an add, or an edit that sets the role a cluster lacked, is watched
     * until the cluster is provisioned, and a remove until it has left AI grid, each replacing any
     * earlier watch of the cluster. An edit of the location label alone starts none and leaves a
     * running one alone: it changes neither what the hub installs nor the name (clusters can't be
     * renamed).
     */
    function landedFn(target: WriteTarget, notificationId?: string, noOp = false) {
      // The user's write landed: the pages poll what it changes fast again (useLoadOptions).
      noteUserAction();
      if (target.origin === 'fulfillment' && target.subject !== 'cluster') {
        const isModel = target.subject === 'model';
        refreshFulfillment(target.subject);
        if (noOp) {
          notify({
            id: notificationId,
            variant: 'success',
            title: `No changes were needed for ${target.subject} ${target.name}`,
          });
          return;
        }
        const previousNotificationId = retireEarlierFulfillmentWatches(target);
        const progress = isModel ? acceptedModelNotice(target) : acceptedSubscriptionNotice(target);
        const record: WatchRecord = {
          ...target,
          key: newKey(),
          stage: isModel ? acceptedModelStage(target) : acceptedSubscriptionStage(target),
          since: now(),
          status: progress.title,
        };
        const id = notificationId ?? previousNotificationId ?? outcomeId(record);
        const atOrigin = isModel ? modelNoticeAtOrigin(progress, 'fulfillment') : subscriptionNoticeAtOrigin(progress);
        notify({ id, read: true, ...atOrigin });
        startWatchFn({ ...record, notificationId: id });
        return;
      }
      refreshFn(target);
      const isCluster = target.subject === 'cluster';
      if (isCluster && target.origin !== 'fulfillment' && target.op === 'update' && !target.role) return;
      const watches = records.current.filter(
        (r) =>
          (r.origin ?? 'provider') === (target.origin ?? 'provider') &&
          statusStages.has(r.stage) &&
          r.subject === target.subject &&
          r.id === target.id,
      );
      const ready = watches.find((r) => r.stage === 'ready');
      if (target.op === 'update' && ready && !isCluster) {
        keep({ ...ready, edit: { name: target.name, since: now() } });
        return;
      }
      for (const earlier of watches) {
        unregisterNotification(earlier.key);
        registered.current.delete(earlier.key);
        lastStatus.current.delete(earlier.key);
        drop(earlier.key);
      }
      if (target.op === 'delete') return;
      const stage = target.op === 'create' || isCluster ? 'ready' : 'changes';
      const provisioning =
        isCluster && target.origin === 'fulfillment' && target.op === 'update' && !target.role ? ready : undefined;
      const acceptedAt = now();
      startWatchFn({
        ...target,
        ...(provisioning?.role && {
          reconciliationSince: acceptedAt,
          role: provisioning.role,
          expected: { ...provisioning.expected, ...target.expected },
        }),
        key: newKey(),
        stage,
        since: provisioning?.role ? provisioning.since : acceptedAt,
      });
    }
    /**
     * Every page showing objects of this kind refetches them: the lists and each one's Get (for
     * clusters, the Clusters list, a cluster's page and the AI grid map).
     */
    function refreshFn({ subject, origin }: WriteTarget) {
      if (subject === 'cluster' && origin === 'fulfillment') {
        void queryClient.invalidateQueries({ queryKey: fulfillmentClustersKey });
        return;
      }
      const schema = { model: Models, subscription: Subscriptions, cluster: Clusters }[subject];
      void queryClient.invalidateQueries({ queryKey: createConnectQueryKey({ schema, cardinality: undefined }) });
    }
    return { startWatch: startWatchFn, landed: landedFn };
  }, [
    keep,
    drop,
    read,
    fulfillmentTransport,
    resend,
    now,
    notify,
    registerNotification,
    unregisterNotification,
    queryClient,
    recoveryPolicy,
    fulfillmentStatusTransport,
  ]);

  // Storage is read once per user: when the user is first known (a reload resumes that user's
  // watches) and when it changes (the previous user's in-memory watches stop). Every run,
  // a transport change included, registers the watches again from memory; a write whose answer
  // this page still awaits keeps it, and one it no longer awaits (a reload) is read back.
  useLayoutEffect(() => {
    mounted.current = true;
    if (owner !== ownerRef.current) {
      const previous = ownerRef.current;
      ownerRef.current = owner;
      if (previous !== undefined) {
        generation.current += 1;
        inFlight.current.clear();
        lastStatus.current.clear();
        records.current = [];
        drafts.current = [];
        if (!recoveryPolicy) removeRecords(storage, watchesKey(previous));
        removeRecords(storage, draftsKey(previous));
      }
      if (owner !== undefined) {
        const stored = readRecords(storage, watchesKey(owner), isRecord);
        const held = records.current;
        records.current = [...held, ...stored.filter((s) => !held.some((r) => r.key === s.key))];
        const storedDrafts = readRecords(storage, draftsKey(owner), isDraft);
        drafts.current = [
          ...drafts.current,
          ...storedDrafts.filter((s) => !drafts.current.some((d) => d.key === s.key)),
        ];
      }
      save();
    }
    const watching = registered.current;
    for (const record of [...records.current]) {
      if (inFlight.current.has(record.key)) continue;
      if (recoveryPolicy && isHeldWrite(record)) continue;
      startWatch(record.stage === 'sent' ? { ...record, stage: 'readback' } : record);
    }
    return () => {
      mounted.current = false;
      for (const key of watching) unregisterNotification(key);
      watching.clear();
    };
  }, [owner, storage, save, startWatch, unregisterNotification, recoveryPolicy]);

  const recheckUnconfirmedWrite = useCallback<BackgroundWritesValue['recheckUnconfirmedWrite']>(
    (key) => {
      const record = records.current.find((candidate) => candidate.key === key && isHeldWrite(candidate));
      if (!owner || ownerRef.current !== owner || !record || registered.current.has(key)) return;
      if (record.origin === 'fulfillment' && record.subject !== 'cluster') {
        startWatch(record);
        return;
      }
      const target = targetOf(record);
      const notificationId = record.notificationId ?? outcomeId(record);
      registered.current.add(key);
      registerNotification({
        id: key,
        callback: async (signal) => {
          const readOriginal: ReadObject = async (subject, id) => {
            const answer = await read(subject, id, signal, target.origin);
            if (answer && (target.op === 'update' || target.op === 'add') && answer.version <= 0) {
              throw new ConnectError(`The original API did not return a version for ${subject} ${id}.`, Code.DataLoss);
            }
            return answer;
          };
          const hasExpectedFields = target.expected && Object.keys(target.expected).length > 0;
          const response =
            target.op === 'delete' ||
            (hasExpectedFields && (target.op === 'create' || (target.version !== undefined && target.version > 0)))
              ? await readBack(target, record.since, readOriginal, () => Infinity)
              : undefined;
          if (signal.aborted) return { status: NotificationResponseStatus.STOP };
          registered.current.delete(key);
          if (response?.status === NotificationResponseStatus.SUCCESS) {
            notify({ id: notificationId, variant: 'success', ...succeededText(target) });
            drop(key);
            landed(target);
          } else {
            notify({
              id: notificationId,
              variant: 'warning',
              title: `Unable to confirm ${record.subject} ${record.name}`,
              message: `The ${record.origin ?? 'provider'} read did not confirm the outcome. The write hold is still in effect.`,
            });
          }
          return { status: NotificationResponseStatus.STOP };
        },
      });
    },
    [owner, read, notify, drop, landed, startWatch, registerNotification],
  );

  const recordVerifiedOutcome = useCallback<BackgroundWritesValue['recordVerifiedOutcome']>(
    (key, outcome) => {
      const record = records.current.find((candidate) => candidate.key === key && isHeldWrite(candidate));
      if (
        !owner ||
        ownerRef.current !== owner ||
        !record ||
        !recoveryPolicy?.canRecordVerifiedOutcome(record.subject)
      ) {
        return false;
      }
      unregisterNotification(key);
      registered.current.delete(key);
      notify({
        id: record.notificationId ?? outcomeId(record),
        variant: 'info',
        title: `Recorded outcome for ${record.subject} ${record.name}`,
        message: `The operator verified at the ${record.origin ?? 'provider'} service that the operation ${outcome === 'applied' ? 'completed' : 'ended without being applied'}.`,
        read: true,
      });
      drop(key);
      return true;
    },
    [owner, recoveryPolicy, notify, drop, unregisterNotification],
  );

  const hasUnconfirmedWrite = useCallback<BackgroundWritesValue['hasUnconfirmedWrite']>(
    (subject) =>
      records.current.some(
        (record) =>
          record.subject === subject &&
          (record.stage === 'sent' ||
            record.stage === 'readback' ||
            record.stage === 'deleting' ||
            isHeldWrite(record)),
      ),
    [],
  );

  const submitWrite = useCallback<BackgroundWritesValue['submitWrite']>(
    async ({ draft, ...target }, send, idOf, versionOf) => {
      const origin = target.origin ?? 'provider';
      if (
        origin === 'fulfillment' &&
        target.subject === 'cluster' &&
        (!fulfillmentTransport || !['add', 'update'].includes(target.op) || target.resend)
      ) {
        throw new ConnectError(
          'Fulfillment write recovery is unavailable for this operation.',
          Code.FailedPrecondition,
        );
      }
      if ((recoveryPolicy || origin === 'fulfillment') && hasUnconfirmedWrite(target.subject)) {
        const held = records.current.filter(
          (record) =>
            record.subject === target.subject &&
            record.subject !== 'cluster' &&
            record.origin === 'fulfillment' &&
            isHeldWrite(record) &&
            !registered.current.has(record.key),
        );
        for (const record of held) startWatch(record);
        throw new ConnectError(unconfirmedWriteBlock(target.subject), Code.FailedPrecondition);
      }
      const publicWrite = origin === 'fulfillment' && target.subject !== 'cluster';
      const uncertain = origin === 'fulfillment' ? isUnknownFulfillmentOutcome : isUnknownOutcome;
      const sentAt = now();
      const key = newKey();
      const started = generation.current;
      // Kept before the request goes out: a reload during the form's wait reads the write back.
      inFlight.current.add(key);
      keep({ ...target, origin, key, stage: 'sent', since: sentAt });
      const answer = send().then(
        (response) =>
          ({ ok: true, landed: landedAs(target, idOf?.(response)), version: versionOf?.(response) }) as const,
        (error: unknown) => ({ ok: false, error }) as const,
      );
      const waited = new AbortController();
      const first = await Promise.race([answer, formWait(waited.signal).then(() => undefined)]);
      waited.abort();

      // The page is gone (its record is read back after the reload), or another user signed in.
      const current = () => mounted.current && started === generation.current;
      const handOver = () => notify({ variant: 'info', ...pendingText(target), read: true });
      const acknowledged = (result: Extract<Awaited<typeof answer>, { ok: true }>, notificationId?: string) => {
        const noOp =
          publicWrite && target.op === 'update' && result.version !== undefined && result.version === target.version;
        if (!publicWrite) {
          notify({
            id: notificationId,
            variant: 'success',
            ...succeededText(result.landed),
            read: notificationId === undefined,
          });
        }
        drop(key);
        landed(result.landed, notificationId, noOp);
      };

      if (first) {
        if (!current()) return 'pending';
        inFlight.current.delete(key);
        if (first.ok) {
          acknowledged(first);
          return 'done';
        }
        if ((recoveryPolicy || origin === 'fulfillment') && uncertain(first.error)) {
          const notificationId = handOver();
          startWatch({ ...target, key, stage: 'readback', since: sentAt, notificationId });
          return 'pending';
        }
        // Any answer within the wait is the form's, as before the notification center, whatever its
        // code: an Unavailable backend is the form's error too. Only a write still unanswered when
        // the wait ends is handed over.
        drop(key);
        throw first.error;
      }

      // Still running: the form leaves, and the answer becomes the outcome of the in-progress entry,
      // unless the page is gone or another user signed in meanwhile: nothing of this write may reach
      // that user's notifications or storage.
      if (!current()) return 'pending';
      const notificationId = handOver();
      keep({ ...target, origin, key, stage: 'sent', since: sentAt, notificationId });
      void answer.then((result) => {
        inFlight.current.delete(key);
        if (!current()) return;
        if (result.ok) {
          acknowledged(result, notificationId);
        } else if (uncertain(result.error)) {
          startWatch({ ...target, key, stage: 'readback', since: sentAt, notificationId });
        } else {
          // Refused after the form left: a create keeps what was submitted, so the toast's link
          // reopens the form with it and the refusal (draftOf).
          drop(key);
          const message = describeError(result.error).message;
          if (draft !== undefined && target.op === 'create') {
            keepDraft({
              key,
              subject: target.subject,
              ...(origin === 'fulfillment' ? { origin } : {}),
              values: draft,
              error: message,
            });
          }
          const failure = {
            variant: 'danger' as const,
            ...failedText(target, message, draft !== undefined && target.op === 'create' ? key : undefined),
          };
          const atOrigin = !publicWrite
            ? failure
            : target.subject === 'model'
              ? modelNoticeAtOrigin(failure, 'fulfillment')
              : subscriptionNoticeAtOrigin(failure);
          notify({ id: notificationId, ...atOrigin });
        }
      });
      return 'pending';
    },
    [
      now,
      formWait,
      notify,
      startWatch,
      landed,
      keep,
      drop,
      keepDraft,
      recoveryPolicy,
      hasUnconfirmedWrite,
      fulfillmentTransport,
    ],
  );

  const followWrite = useCallback<BackgroundWritesValue['followWrite']>(
    (target) => {
      if (owner !== ownerRef.current) return;
      // In answer to the user's own click: kept in the drawer as read, as a fast submitWrite's.
      notify({ variant: 'success', ...succeededText(target), read: true });
      landed(target);
    },
    [notify, landed, owner],
  );

  const draftOf = useCallback((id: string) => drafts.current.find((d) => d.key === id), []);
  const value = useMemo(
    () => ({
      submitWrite,
      followWrite,
      draftOf,
      hasUnconfirmedWrite,
      unconfirmedWrites,
      recheckUnconfirmedWrite,
      recordVerifiedOutcome,
    }),
    [
      submitWrite,
      followWrite,
      draftOf,
      hasUnconfirmedWrite,
      unconfirmedWrites,
      recheckUnconfirmedWrite,
      recordVerifiedOutcome,
    ],
  );
  return <BackgroundWritesContext.Provider value={value}>{children}</BackgroundWritesContext.Provider>;
};
