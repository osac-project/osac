// The Subscriptions pages' calls to the backend over Connect (docs/connect.md): Subscriptions/List,
// Get, Create, Update and Delete, Models/List for the models the subscriptions name, and
// Tenants/List for the organization select. Reads poll as the Clusters and Models pages do
// (useClusters.ts); writes are sent from the app root (useBackgroundWrites), which refetches every
// Subscriptions query once they land.
import { useCallback, useContext, useLayoutEffect, useMemo, useRef } from 'react';
import { Code, ConnectError } from '@connectrpc/connect';
import { skipToken } from '@tanstack/react-query';
import { create as createMessage, toJsonString, type MessageInitShape } from '@bufbuild/protobuf';
import { callUnaryMethod, useQuery, useTransport } from '@connectrpc/connect-query';
import { useBackgroundWrites } from '../../notifications/useBackgroundWrites';
import { sentSubscriptionFields } from '../../notifications/writeFields';
import { SubscriptionSchema, type Subscription } from '../../gen/ai_grid/v1/subscription_type_pb';
import {
  SubscriptionsCreateRequestSchema,
  type SubscriptionsGetResponse,
  type SubscriptionsListResponse,
  type SubscriptionsUpdateRequestSchema,
} from '../../gen/ai_grid/v1/subscriptions_service_pb';
import {
  create,
  delete$ as remove,
  get,
  list,
  update,
} from '../../gen/ai_grid/v1/subscriptions_service-Subscriptions_connectquery';
import { useLoadOptions, useLoaded, type Loaded } from '../clusters/useClusters';
import { displayNameOf } from '../models/modelView';
import { changingSubscriptionInfoOf, changingSubscriptionOf } from './subscriptionText';
import { FulfillmentDirectoryContext } from '../organizations/tenantDirectory';
import { fulfillmentSubscriptionWrites } from './fulfillmentSubscriptionWrites';
import { useSubscriptionReadTransport, useSubscriptionWriteTransport } from './subscriptionReadTransport';
import { useFulfillmentSubscription, useFulfillmentSubscriptionList } from './useFulfillmentSubscriptionReads';

const subscriptionItems = (answer: SubscriptionsListResponse | undefined) => answer?.items ?? [];
const subscriptionInfo = (answer: SubscriptionsGetResponse | undefined) => (answer?.object ? answer : undefined);

/** The subscriptions in the answer still changing (changingSubscriptionOf); undefined when none is. */
const anyUnsettled = (answer: SubscriptionsListResponse) =>
  answer.items.map(changingSubscriptionOf).filter(Boolean).join('\n') || undefined;

/** Every subscription, from Subscriptions/List. */
export const useSubscriptionList = (): Loaded<Subscription[]> => {
  const transport = useSubscriptionReadTransport();
  const provider = useLoaded(
    useQuery(list, transport ? skipToken : {}, useLoadOptions(anyUnsettled)),
    subscriptionItems,
  );
  const fulfillment = useFulfillmentSubscriptionList(transport);
  return transport ? fulfillment : provider;
};

export { useModelsByIds } from '../models/useModels';

/**
 * One subscription with its auth policies and model registrations, from Subscriptions/Get. By
 * default it loads once: the edit page keeps the first answer (EditSubscriptionPage), so a save is
 * checked against the version it started from. `poll: true`, as its page passes, polls while the
 * subscription or a model registration is still changing (isUnsettledSubscriptionInfo), and stops
 * once nothing is.
 */
export const useSubscription = (
  id: string,
  { poll = false }: { poll?: boolean } = {},
): Loaded<SubscriptionsGetResponse | undefined> => {
  const polling = useLoadOptions(changingSubscriptionInfoOf, false);
  const options = poll ? polling : ({ retry: false, refetchInterval: false } as const);
  const transport = useSubscriptionReadTransport();
  const provider = useLoaded(useQuery(get, transport ? skipToken : { id }, options), subscriptionInfo);
  const fulfillment = useFulfillmentSubscription(transport, id, options);
  return transport ? fulfillment : provider;
};

/**
 * Subscriptions/Create, Update and Delete, sent from the app root (useBackgroundWrites): a write
 * that outlasts the form's short wait keeps running when the form leaves (`pending`), and the
 * notification center reports how it ended. The center refetches the subscriptions once a write
 * lands. A failure that comes back within the wait is the ConnectError, as before.
 */
export const useSubscriptionWrites = () => {
  const transport = useTransport();
  const { submitWrite } = useBackgroundWrites();
  const publicRead = useSubscriptionReadTransport();
  const publicTransport = useSubscriptionWriteTransport();
  const directory = useContext(FulfillmentDirectoryContext);
  const tenantCheck = useRef<AbortController>(undefined);
  useLayoutEffect(() => () => tenantCheck.current?.abort(), [publicTransport, directory]);
  const beginTenantCheck = useCallback(() => {
    tenantCheck.current?.abort();
    tenantCheck.current = new AbortController();
    return tenantCheck.current.signal;
  }, []);
  const publicWrites = useMemo(
    () =>
      publicTransport && directory
        ? fulfillmentSubscriptionWrites(publicTransport, directory.tenantOrganizationIds, submitWrite)
        : undefined,
    [publicTransport, directory, submitWrite],
  );
  return useMemo(
    () => ({
      /**
       * `draft` is the subscription as sent (JSON), kept should the backend refuse it after the form
       * left; `organization` its organization's name, for the notification that it is active.
       */
      createSubscription: (
        request: MessageInitShape<typeof SubscriptionsCreateRequestSchema>,
        name: string,
        draft?: unknown,
        organization?: string,
        requestToken: string = crypto.randomUUID(),
      ) => {
        if (publicRead) {
          if (!publicWrites) throw new ConnectError('Public subscription writes are paused.', Code.FailedPrecondition);
          return publicWrites.create(
            createMessage(SubscriptionSchema, request.object),
            name,
            beginTenantCheck(),
            draft,
            organization,
          );
        }
        // One token per create: the form passes the same one for each submit (a first send whose
        // outcome the form couldn't tell may have landed), and a retry of a lost answer resends it.
        const sent = createMessage(SubscriptionsCreateRequestSchema, { ...request, requestToken });
        return submitWrite(
          {
            subject: 'subscription',
            op: 'create',
            id: request.object?.id ?? '',
            name,
            // What a lost answer's read-back must find to confirm this write.
            expected: sentSubscriptionFields(request.object),
            ...(organization ? { organization } : {}),
            draft,
            resend: toJsonString(SubscriptionsCreateRequestSchema, sent),
          },
          () => callUnaryMethod(transport, create, sent),
          // The backend adds a suffix to the requested id: its answer names the subscription.
          (response) => response.object?.id,
        );
      },
      updateSubscription: (
        request: MessageInitShape<typeof SubscriptionsUpdateRequestSchema>,
        name: string,
        initialStatus?: string,
      ) => {
        if (publicRead) {
          if (!publicWrites) throw new ConnectError('Public subscription writes are paused.', Code.FailedPrecondition);
          return publicWrites.update(
            createMessage(SubscriptionSchema, request.object),
            request.updateMask?.paths ?? [],
            name,
            beginTenantCheck(),
            initialStatus,
          );
        }
        return submitWrite(
          {
            subject: 'subscription',
            op: 'update',
            id: request.object?.id ?? '',
            name,
            version: request.object?.metadata?.version ?? 0,
            expected: sentSubscriptionFields(request.object, request.updateMask?.paths),
          },
          () => callUnaryMethod(transport, update, request),
        );
      },
      deleteSubscription: (subscription: Subscription) => {
        if (publicRead) {
          if (!publicWrites) throw new ConnectError('Public subscription writes are paused.', Code.FailedPrecondition);
          return publicWrites.delete(subscription, displayNameOf(subscription), beginTenantCheck());
        }
        return submitWrite(
          { subject: 'subscription', op: 'delete', id: subscription.id, name: displayNameOf(subscription) },
          // The version read; the backend refuses a stale one (zero would skip the check).
          () =>
            callUnaryMethod(transport, remove, {
              id: subscription.id,
              resourceVersion: subscription.metadata?.version ?? 0,
            }),
        );
      },
      /** The subscription as the backend has it now, for a retry after a failed delete. */
      reload: async (id: string) => {
        if (!publicRead) return (await callUnaryMethod(transport, get, { id })).object;
        if (!publicWrites) throw new ConnectError('Public subscription writes are paused.', Code.FailedPrecondition);
        return publicWrites.reload(id);
      },
    }),
    [transport, publicRead, publicWrites, submitWrite, beginTenantCheck],
  );
};
