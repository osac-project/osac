import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { callUnaryMethod, createConnectQueryKey, useQuery as useConnectQuery } from '@connectrpc/connect-query';
import { skipToken, useQuery } from '@tanstack/react-query';
import { get, list } from '../../gen-fulfillment/osac/public/v1/models_service-Models_connectquery';
import type { ModelsGetResponse } from '../../gen-fulfillment/osac/public/v1/models_service_pb';
import { FULFILLMENT_MODEL_CATALOG_KEY } from './modelReadTransport';
import { useLoaded, useLoadOptions } from '../clusters/useClusters';
import { changingOf, toModelView, type ModelView } from './modelView';

const PAGE_SIZE = 100;
const selectList = (models: ModelView[] | undefined) => models ?? [];
const selectModel = (answer: ModelsGetResponse | undefined) => answer?.object && toModelView(answer.object);
const unsettledList = (models: ModelView[]) => models.map(changingOf).filter(Boolean).join('\n') || undefined;
const unsettledModel = (answer: ModelsGetResponse) => {
  const model = selectModel(answer);
  return model && changingOf(model);
};

const loadCatalog = async (transport: Transport, filter: string | undefined, signal: AbortSignal) => {
  const models = new Map<string, ModelView>();
  let offset = 0;
  for (;;) {
    const page = await callUnaryMethod(transport, list, { offset, limit: PAGE_SIZE, order: 'id', filter }, { signal });
    for (const model of page.items) models.set(model.id, toModelView(model));
    offset += page.items.length;
    if (offset >= page.total) return [...models.values()];
    if (!page.items.length) throw new ConnectError('The model catalog changed during loading.', Code.Unavailable);
  }
};

export const useFulfillmentModelList = (
  transport: Transport | undefined,
  filter: { filter?: string } | typeof skipToken,
) => {
  const query = useQuery({
    queryKey: [
      ...FULFILLMENT_MODEL_CATALOG_KEY,
      createConnectQueryKey({ schema: list, input: filter, transport, cardinality: 'finite' }),
    ],
    queryFn:
      transport && filter !== skipToken ? ({ signal }) => loadCatalog(transport, filter.filter, signal) : skipToken,
    ...useLoadOptions(unsettledList),
  });
  return useLoaded(query, selectList);
};

export const useFulfillmentModel = (transport: Transport | undefined, id: string, options: { poll: boolean }) => {
  const polling = useLoadOptions(unsettledModel);
  return useLoaded(
    useConnectQuery(get, transport ? { id } : skipToken, {
      ...(options.poll ? polling : { retry: false, refetchInterval: false }),
      transport,
    }),
    selectModel,
  );
};
