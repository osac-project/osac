import { useQuery } from '@connectrpc/connect-query';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import { get, list } from '../../gen-fulfillment/osac/public/v1/models_service-Models_connectquery';
import { ModelPhase, type Model } from '../../gen-fulfillment/osac/public/v1/model_type_pb';
import { useLoaded, useLoadOptions } from '../../pages/clusters/useClusters';
import { useFulfillmentTransport } from '../fulfillmentTransport';

export const useFulfillmentModels = () =>
  useLoaded(
    useQuery(list, {}, { ...useLoadOptions(), transport: useFulfillmentTransport() }),
    (answer) => answer?.items ?? [],
  );

export const useFulfillmentModel = (id: string) =>
  useLoaded(
    useQuery(get, { id }, { ...useLoadOptions(), transport: useFulfillmentTransport() }),
    (answer) => answer?.object,
  );

const phaseLabels: Record<ModelPhase, string> = {
  [ModelPhase.UNSPECIFIED]: 'Unknown',
  [ModelPhase.PENDING]: 'Pending',
  [ModelPhase.READY]: 'Ready',
  [ModelPhase.PARTIALLY_AVAILABLE]: 'Partially ready',
  [ModelPhase.FAILED]: 'Failed',
};

export const phaseLabel = (model: Model) => phaseLabels[model.status?.phase ?? ModelPhase.UNSPECIFIED] ?? 'Unknown';

export const creationTime = (model: Model) =>
  model.metadata?.creationTimestamp && timestampDate(model.metadata.creationTimestamp).toISOString();
