import { fromJson, toJson } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { callUnaryMethod, createConnectQueryKey } from '@connectrpc/connect-query';
import { skipToken, useQuery } from '@tanstack/react-query';
import { get, list } from '../../gen-fulfillment/osac/public/v1/subscriptions_service-Subscriptions_connectquery';
import { SubscriptionSchema as PublicSubscriptionSchema } from '../../gen-fulfillment/osac/public/v1/subscription_type_pb';
import { SubscriptionsGetResponseSchema as PublicGetSchema } from '../../gen-fulfillment/osac/public/v1/subscriptions_service_pb';
import { SubscriptionSchema, type Subscription } from '../../gen/ai_grid/v1/subscription_type_pb';
import {
  SubscriptionsGetResponseSchema,
  type SubscriptionsGetResponse,
} from '../../gen/ai_grid/v1/subscriptions_service_pb';
import { useLoaded, useLoadOptions } from '../clusters/useClusters';
import { FULFILLMENT_SUBSCRIPTION_CATALOG_KEY } from './subscriptionReadTransport';
import { changingSubscriptionOf } from './subscriptionText';

const pageSize = 100;
const selectList = (items: Subscription[] | undefined) => items ?? [];
const selectGet = (answer: SubscriptionsGetResponse | undefined) => answer;
const unsettled = (items: Subscription[]) => items.map(changingSubscriptionOf).filter(Boolean).join('\n') || undefined;

const loadCatalog = async (transport: Transport, filter: string | undefined, signal: AbortSignal) => {
  const subscriptions = new Map<string, Subscription>();
  let offset = 0;
  for (;;) {
    const { items, total, size } = await callUnaryMethod(
      transport,
      list,
      { offset, limit: pageSize, order: 'id', filter },
      { signal },
    );
    if (size !== items.length || (!size && offset < total)) {
      throw new ConnectError(`Invalid subscription page at offset ${offset}.`, Code.Unavailable);
    }
    // The existing read views consume the shared fields of the two schemas. Decode by field name
    // so each service retains its own generated descriptors and protobuf field numbers.
    for (const item of items) {
      subscriptions.set(
        item.id,
        fromJson(SubscriptionSchema, toJson(PublicSubscriptionSchema, item), { ignoreUnknownFields: true }),
      );
    }
    offset += size;
    if (offset >= total) return [...subscriptions.values()];
  }
};

export const useFulfillmentSubscriptionList = (transport: Transport | undefined, filter?: string) =>
  useLoaded(
    useQuery({
      queryKey: [
        ...FULFILLMENT_SUBSCRIPTION_CATALOG_KEY,
        createConnectQueryKey({ schema: list, input: { filter }, transport, cardinality: 'finite' }),
      ],
      queryFn: transport ? ({ signal }) => loadCatalog(transport, filter, signal) : skipToken,
      ...useLoadOptions(unsettled),
    }),
    selectList,
  );

export const useFulfillmentSubscription = (
  transport: Transport | undefined,
  id: string,
  options: ReturnType<typeof useLoadOptions<SubscriptionsGetResponse>>,
) => {
  const query = useQuery({
    queryKey: createConnectQueryKey({ schema: get, input: { id }, transport, cardinality: 'finite' }),
    queryFn: transport
      ? async ({ signal }) => {
          const answer = await callUnaryMethod(transport, get, { id }, { signal });
          if (!answer.object) throw new ConnectError(`Subscription ${id} was not found.`, Code.NotFound);
          if (answer.object.id !== id) {
            throw new ConnectError(`Requested subscription ${id}, received ${answer.object.id}.`, Code.DataLoss);
          }
          return fromJson(SubscriptionsGetResponseSchema, toJson(PublicGetSchema, answer), {
            ignoreUnknownFields: true,
          });
        }
      : skipToken,
    ...options,
  });
  return useLoaded(query, selectGet);
};
