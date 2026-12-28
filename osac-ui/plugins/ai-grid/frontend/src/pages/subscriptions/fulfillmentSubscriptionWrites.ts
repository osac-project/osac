import { fromJson, toJson } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { callUnaryMethod } from '@connectrpc/connect-query';
import {
  create,
  delete$,
  get,
  update,
} from '../../gen-fulfillment/osac/public/v1/subscriptions_service-Subscriptions_connectquery';
import { get as getTenant } from '../../gen-fulfillment/osac/public/v1/tenants_service-Tenants_connectquery';
import {
  SubscriptionSchema as PublicSubscriptionSchema,
  type Subscription as PublicSubscription,
} from '../../gen-fulfillment/osac/public/v1/subscription_type_pb';
import { SubscriptionSchema, type Subscription } from '../../gen/ai_grid/v1/subscription_type_pb';
import type { BackgroundWritesValue } from '../../notifications/useBackgroundWrites';
import {
  fulfillmentSubscriptionFields,
  holdsSent,
  sentFulfillmentSubscriptionFields,
  type WriteFields,
} from '../../notifications/writeFields';

const verifySubscriptionTenant = async (
  transport: Transport,
  tenantOrganizationIds: Readonly<Record<string, string>>,
  id: string,
  signal: AbortSignal,
) => {
  if (!id || !Object.hasOwn(tenantOrganizationIds, id)) {
    throw new ConnectError('Choose a verified OSAC tenant with an organization mapping.', Code.FailedPrecondition);
  }
  const { object } = await callUnaryMethod(transport, getTenant, { id }, { signal });
  if (object?.id !== id) {
    throw new ConnectError(`Unable to verify OSAC tenant ${id}.`, Code.FailedPrecondition);
  }
};

const toPublic = (subscription: Subscription) =>
  fromJson(PublicSubscriptionSchema, toJson(SubscriptionSchema, subscription));

export const loadFulfillmentSubscription = async (transport: Transport, id: string) => {
  const { object } = await callUnaryMethod(transport, get, { id });
  if (!object || object.id !== id) {
    throw new ConnectError(`Unable to verify subscription ${id}.`, Code.DataLoss);
  }
  return fromJson(SubscriptionSchema, toJson(PublicSubscriptionSchema, object), { ignoreUnknownFields: true });
};

const unknownOutcome = (id: string, cause?: unknown) =>
  new ConnectError(`Unable to confirm the write for subscription ${id}.`, Code.Unavailable, undefined, [], cause);

const verifiedVersion = (
  saved: PublicSubscription | undefined,
  id: string,
  expected: WriteFields,
  minimumVersion: number,
) => {
  const version = saved?.metadata?.version ?? 0;
  if (saved?.id !== id || version < minimumVersion || !holdsSent(expected, fulfillmentSubscriptionFields(saved))) {
    throw unknownOutcome(id);
  }
  return version;
};

const versionOf = ({ id, metadata }: Subscription) => {
  if (!metadata?.version || metadata.version < 1) {
    throw new ConnectError(`Subscription ${id} has no current version.`, Code.FailedPrecondition);
  }
  return metadata.version;
};

export const fulfillmentSubscriptionWrites = (
  transport: Transport,
  mappings: Readonly<Record<string, string>>,
  submitWrite: BackgroundWritesValue['submitWrite'],
) => {
  const verifyTenant = (object: Subscription, signal: AbortSignal) =>
    verifySubscriptionTenant(transport, mappings, object.spec?.organization?.id ?? '', signal);

  return {
    create: async (object: Subscription, name: string, signal: AbortSignal, draft?: unknown, organization?: string) => {
      await verifyTenant(object, signal);
      signal.throwIfAborted();
      const publicObject = toPublic(object);
      const expected = sentFulfillmentSubscriptionFields(publicObject);
      return submitWrite(
        {
          subject: 'subscription',
          op: 'create',
          origin: 'fulfillment',
          id: object.id,
          name,
          expected,
          draft,
          organization,
        },
        async () => {
          const response = await callUnaryMethod(transport, create, { object: publicObject });
          verifiedVersion(response.object, object.id, expected, 1);
        },
      );
    },
    update: async (
      object: Subscription,
      paths: string[],
      name: string,
      signal: AbortSignal,
      initialStatus?: string,
    ) => {
      const version = versionOf(object);
      if (!paths.length) throw new ConnectError('No subscription changes to save.', Code.InvalidArgument);
      await verifyTenant(object, signal);
      signal.throwIfAborted();
      const publicObject = toPublic(object);
      const expected = sentFulfillmentSubscriptionFields(publicObject, paths);
      // Write only the changed values, even for subfields of spec. Keep the tenant ID for the
      // authorization check above; it is immutable and does not belong in the mutation payload.
      return submitWrite(
        {
          subject: 'subscription',
          op: 'update',
          origin: 'fulfillment',
          id: object.id,
          name,
          version,
          expected,
          initialStatus,
        },
        async () => {
          const spec = publicObject.spec;
          const response = await callUnaryMethod(transport, update, {
            object: {
              id: object.id,
              metadata: {
                name: object.id,
                version,
                ...(paths.includes('metadata.annotations') && { annotations: publicObject.metadata?.annotations }),
              },
              spec: paths.some((path) => path.startsWith('spec.'))
                ? {
                    ...(paths.includes('spec.owner') && { owner: spec?.owner }),
                    ...(paths.includes('spec.model_refs') && { modelRefs: spec?.modelRefs }),
                    ...(paths.includes('spec.priority') && { priority: spec?.priority }),
                    ...(paths.includes('spec.inference_priority') && { inferencePriority: spec?.inferencePriority }),
                  }
                : undefined,
            },
            updateMask: { paths },
            lock: true,
          });
          return verifiedVersion(response.object, object.id, expected, version);
        },
        undefined,
        (savedVersion) => savedVersion,
      );
    },
    delete: async (object: Subscription, name: string, signal: AbortSignal) => {
      const version = versionOf(object);
      await verifyTenant(object, signal);
      signal.throwIfAborted();
      return submitWrite(
        { subject: 'subscription', op: 'delete', origin: 'fulfillment', id: object.id, name, version },
        async () => {
          await callUnaryMethod(transport, delete$, { id: object.id, resourceVersion: version });
          try {
            const saved = await loadFulfillmentSubscription(transport, object.id);
            if (saved.metadata?.deletionTimestamp) return;
          } catch (cause) {
            if (ConnectError.from(cause).code === Code.NotFound) return;
            throw unknownOutcome(object.id, cause);
          }
          throw unknownOutcome(object.id);
        },
      );
    },
    reload: (id: string) => loadFulfillmentSubscription(transport, id),
  };
};
