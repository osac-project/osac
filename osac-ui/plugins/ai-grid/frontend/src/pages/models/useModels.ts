// The Models pages' calls to the backend's Models API over Connect (ai_grid.v1.Models, through the
// BFF's relay), and Subscriptions/List for the subscriptions that use a model. Reads poll as the
// Clusters pages do (useClusters.ts); writes are sent from the app root (useBackgroundWrites), which
// refetches every Models query once they land.
import { useLayoutEffect, useMemo, useRef } from 'react';
import { callUnaryMethod, useQuery, useTransport } from '@connectrpc/connect-query';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import {
  create as createFulfillmentModel,
  delete$ as deleteFulfillmentModel,
  get as getFulfillmentModel,
  update as updateFulfillmentModel,
} from '../../gen-fulfillment/osac/public/v1/models_service-Models_connectquery';
import { skipToken, useQuery as useReactQuery } from '@tanstack/react-query';
import { toServiceError } from '../../api/connect/errors';
import { statusOf } from '../../notifications/writeWatches';
import { useBackgroundWrites, type WriteOutcome } from '../../notifications/useBackgroundWrites';
import { sentFulfillmentModelFields, sentModelFields } from '../../notifications/writeFields';
import {
  type ModelsGetResponse,
  type ModelsListPlacementClustersResponse,
  type ModelsListResponse,
} from '../../gen/ai_grid/v1/models_service_pb';
import {
  create,
  delete$,
  get,
  list,
  listPlacementClusters,
  update,
} from '../../gen/ai_grid/v1/models_service-Models_connectquery';
import { list as listSubscriptions } from '../../gen/ai_grid/v1/subscriptions_service-Subscriptions_connectquery';
import type { Subscription } from '../../gen/ai_grid/v1/subscription_type_pb';
import type { SubscriptionsListResponse } from '../../gen/ai_grid/v1/subscriptions_service_pb';
import { useLoadOptions, useLoaded, type Loaded } from '../clusters/useClusters';
import type { ModelDraft } from './modelDraft';
import { createRequestOf, updateRequestOf, type ModelInput } from './modelRequests';
import { changingOf, olderServedNameOf, titleOf, toModelView, type ModelView } from './modelView';
import { useSharedCatalogSource, useSubscriptionReadTransport } from '../subscriptions/subscriptionReadTransport';
import { useFulfillmentSubscriptionList } from '../subscriptions/useFulfillmentSubscriptionReads';
import { useModelReadTransport, useModelWriteTransport } from './modelReadTransport';
import { fulfillmentCreateRequestOf, loadFulfillmentPlacementClusters } from './fulfillmentModelCreate';
import { useFulfillmentModel, useFulfillmentModelList } from './useFulfillmentModelReads';

const modelViews = (answer: ModelsListResponse | undefined) => answer?.items.map(toModelView) ?? [];
const modelView = (answer: ModelsGetResponse | undefined) => answer?.object && toModelView(answer.object);
const clusterNames = (answer: ModelsListPlacementClustersResponse | undefined) => answer?.clusters ?? [];
const subscriptionItems = (answer: SubscriptionsListResponse | undefined) => answer?.items ?? [];

/** The models in the answer still changing (changingOf), so the page polls sooner; undefined when none is. */
const anyUnsettled = (answer: ModelsListResponse) =>
  modelViews(answer).map(changingOf).filter(Boolean).join('\n') || undefined;
const unsettledModel = (answer: ModelsGetResponse) => {
  const model = modelView(answer);
  return model && changingOf(model);
};

const useModelsMatching = (filter: { filter?: string } | typeof skipToken = {}): Loaded<ModelView[]> => {
  const transport = useModelReadTransport();
  const provider = useLoaded(useQuery(list, transport ? skipToken : filter, useLoadOptions(anyUnsettled)), modelViews);
  const fulfillment = useFulfillmentModelList(transport, filter);
  const models = transport ? fulfillment : provider;
  return filter === skipToken ? { ...models, loaded: true } : models;
};

/** Every model, from Models/List. */
export const useModelList = (): Loaded<ModelView[]> => useModelsMatching();

/** Models referenced by the subscriptions on screen. IDs must be DNS labels. */
export const useModelsByIds = (ids: string[]): Loaded<ModelView[]> => {
  const validIds = [...new Set(ids.filter((id) => /^[a-z0-9-]+$/.test(id)))].sort();
  return useModelsMatching(
    validIds.length ? { filter: `this.id in [${validIds.map((id) => `"${id}"`).join(', ')}]` } : skipToken,
  );
};

/**
 * One model from Models/Get. `poll: false` loads it once, as the edit page does, so the wizard starts
 * from the version the user saw.
 */
export const useModel = (id: string, { poll = true }: { poll?: boolean } = {}): Loaded<ModelView | undefined> => {
  const transport = useModelReadTransport();
  const options = useLoadOptions(unsettledModel);
  // The edit page passes poll: false on purpose: its wizard holds the snapshot it started from
  // (ModelEditPage), and a save is checked against that version.
  const provider = useLoaded(
    useQuery(get, transport ? skipToken : { id }, poll ? options : { retry: false, refetchInterval: false }),
    modelView,
  );
  const fulfillment = useFulfillmentModel(transport, id, { poll });
  return transport ? fulfillment : provider;
};

/**
 * The clusters a model can be placed on, from Models/ListPlacementClusters: loaded when the wizard
 * opens and again on `refresh`, not polled.
 */
const loadedClusterNames = (names: string[] | undefined) => names ?? [];
export const usePlacementClusters = (): Loaded<string[]> => {
  const transport = useModelWriteTransport();
  const provider = useLoaded(
    useQuery(listPlacementClusters, transport ? skipToken : {}, { retry: false }),
    clusterNames,
  );
  const fulfillment = useLoaded(
    useReactQuery({
      queryKey: ['ai-grid', 'fulfillment-model-placement'],
      queryFn: transport ? ({ signal }) => loadFulfillmentPlacementClusters(transport, signal) : skipToken,
      retry: false,
    }),
    loadedClusterNames,
  );
  return transport ? fulfillment : provider;
};

/** What the wizard and the delete dialog write, and how the dialog loads a model again. */
export type ModelWrites = {
  /** `pending` when the write outlasted the form's wait and the notification center follows it. */
  /** `draft` is the wizard's state, kept should the backend refuse the deploy after the wizard left. */
  createModel: (input: ModelInput, draft?: ModelDraft) => Promise<WriteOutcome>;
  /** Sends the changed fields with `lock`; resolves to false when nothing changed. */
  updateModel: (model: ModelView, input: ModelInput) => Promise<WriteOutcome | false>;
  deleteModel: (model: ModelView) => Promise<WriteOutcome>;
  loadModel: (id: string) => Promise<ModelView | undefined>;
};

const requireModelVersion = (model: ModelView) => {
  if (model.version <= 0) {
    throw new ConnectError(`Reload model ${model.id} to get its current version.`, Code.FailedPrecondition);
  }
};

/**
 * Models/Create, Update and Delete, sent from the app root (useBackgroundWrites): a write that
 * outlasts the form's short wait keeps running when the form leaves, and the notification center
 * reports how it ended. The center refetches every Models query once a write lands. A failure that
 * comes back within the wait is the ServiceError the pages already show (toServiceError): Aborted,
 * a stale version, is a conflict; InvalidArgument the backend's message.
 */
export const useModelWrites = (): ModelWrites => {
  const transport = useTransport();
  const fulfillment = useModelWriteTransport();
  const fulfillmentReads = useModelReadTransport();
  const { submitWrite } = useBackgroundWrites();
  const pendingPublicSave = useRef<AbortController>(undefined);
  useLayoutEffect(() => () => pendingPublicSave.current?.abort(), [fulfillment]);
  return useMemo(() => {
    const call = async <T>(fn: () => Promise<T>) => {
      try {
        return await fn();
      } catch (err) {
        throw toServiceError(err);
      }
    };
    const beginPublicSave = () => {
      pendingPublicSave.current?.abort();
      const controller = new AbortController();
      pendingPublicSave.current = controller;
      return controller.signal;
    };
    const checkPlacement = async (service: Transport, clusters: string[], existing: string[], signal: AbortSignal) => {
      signal.throwIfAborted();
      if (!clusters.length) throw new ConnectError('Select at least one cluster.', Code.InvalidArgument);
      const added = clusters.filter((name) => !existing.includes(name));
      if (!added.length) return;
      const eligible = await loadFulfillmentPlacementClusters(service, signal);
      const removed = added.filter((name) => !eligible.includes(name));
      if (removed.length) {
        throw new ConnectError(
          `Selected clusters are no longer available: ${removed.join(', ')}.`,
          Code.InvalidArgument,
        );
      }
    };
    return {
      createModel: (input, draft) => {
        if (fulfillment) {
          return call(async () => {
            const signal = beginPublicSave();
            const request = fulfillmentCreateRequestOf(input);
            const expected = await sentFulfillmentModelFields(request.object);
            await checkPlacement(fulfillment, input.clusters, [], signal);
            signal.throwIfAborted();
            return submitWrite(
              {
                origin: 'fulfillment',
                subject: 'model',
                op: 'create',
                id: input.name,
                name: input.displayName.trim() || input.name,
                expected,
                clusters: input.clusters,
                draft,
              },
              async () => {
                const response = await callUnaryMethod(fulfillment, createFulfillmentModel, request);
                if (response.object?.id !== input.name) {
                  throw new ConnectError('The response did not identify the created model.', Code.Unavailable);
                }
                return response;
              },
            );
          });
        }
        const request = createRequestOf(input);
        return call(() =>
          submitWrite(
            {
              subject: 'model',
              op: 'create',
              id: input.name,
              name: input.displayName.trim() || input.name,
              // What a lost answer's read-back must find to confirm this deploy.
              expected: sentModelFields(request.object),
              clusters: input.clusters,
              draft,
            },
            () => callUnaryMethod(transport, create, request),
          ),
        );
      },
      updateModel: async (model, input) => {
        const request = updateRequestOf(model, input);
        if (!request) return false;
        if (fulfillment) {
          return call(async () => {
            requireModelVersion(model);
            const legacyName = olderServedNameOf(model);
            if (legacyName) {
              throw new ConnectError(
                `This model serves as ${legacyName}. Fulfillment requires the serving name to match the resource name ${model.id} before it can be edited.`,
                Code.FailedPrecondition,
              );
            }
            const signal = beginPublicSave();
            const { object } = request;
            const { spec } = object;
            // Fulfillment replaces spec.model as a whole, including an explicitly set serving name.
            const publicRequest = spec.model
              ? {
                  ...request,
                  object: { ...object, spec: { ...spec, model: { ...spec.model, name: model.modelName } } },
                }
              : request;
            const expected = await sentFulfillmentModelFields(publicRequest.object, publicRequest.updateMask?.paths);
            if (spec.placement)
              await checkPlacement(fulfillment, input.clusters, model.placementClusters ?? [], signal);
            signal.throwIfAborted();
            return submitWrite(
              {
                origin: 'fulfillment',
                subject: 'model',
                op: 'update',
                id: model.id,
                name: input.displayName.trim() || model.id,
                version: model.version,
                expected,
                initialStatus: statusOf({ version: model.version, model }),
                clusters: input.clusters.length ? input.clusters : model.selectedClusters,
              },
              async () => {
                const response = await callUnaryMethod(fulfillment, updateFulfillmentModel, publicRequest);
                if (response.object?.id !== model.id) {
                  throw new ConnectError('The response did not identify the updated model.', Code.Unavailable);
                }
                return response;
              },
              undefined,
              ({ object }) => object?.metadata?.version,
            );
          });
        }
        return call(() =>
          submitWrite(
            {
              subject: 'model',
              op: 'update',
              id: model.id,
              name: input.displayName.trim() || model.id,
              version: model.version,
              expected: sentModelFields(request.object, request.updateMask?.paths),
              clusters: input.clusters.length ? input.clusters : model.selectedClusters,
            },
            () => callUnaryMethod(transport, update, request),
          ),
        );
      },
      deleteModel: (model) =>
        call(() => {
          if (fulfillment) {
            requireModelVersion(model);
            return submitWrite(
              {
                origin: 'fulfillment',
                subject: 'model',
                op: 'delete',
                id: model.id,
                name: titleOf(model),
                version: model.version,
                clusters: model.selectedClusters,
              },
              () =>
                callUnaryMethod(fulfillment, deleteFulfillmentModel, { id: model.id, resourceVersion: model.version }),
            );
          }
          return submitWrite(
            { subject: 'model', op: 'delete', id: model.id, name: titleOf(model), clusters: model.selectedClusters },
            () =>
              // The version the user confirmed: a stale one is Aborted (ModelsDeleteRequest.resource_version).
              callUnaryMethod(transport, delete$, { id: model.id, resourceVersion: model.version }),
          );
        }),
      loadModel: async (id) => {
        if (fulfillmentReads) {
          return call(async () => {
            const { object } = await callUnaryMethod(fulfillmentReads, getFulfillmentModel, { id });
            if (object?.id !== id) {
              throw new ConnectError('The response did not identify the model.', Code.Unavailable);
            }
            return toModelView(object);
          });
        }
        const { object } = await call(() => callUnaryMethod(transport, get, { id }));
        return object && toModelView(object);
      },
    };
  }, [transport, fulfillment, fulfillmentReads, submitWrite]);
};

/**
 * The CEL filter for the subscriptions with a model ref joined to this model: the backend sets
 * `model_id` on a ref that names the model's MaaSModelRef (SubscriptionModelRef.model_id), and
 * evaluates the filter after that join (subscriptions_server.go, List). Ids are DNS labels, so the
 * id needs no escaping; any other value matches nothing.
 */
export const usingModelFilter = (id: string) =>
  /^[a-z0-9-]+$/.test(id) ? `this.spec.model_refs.exists(r, r.model_id == "${id}")` : 'false';

/** The subscriptions that use the model, from Subscriptions/List; loaded once. */
export const useSubscriptionsUsingModel = (id: string): Loaded<Subscription[]> => {
  const transport = useSubscriptionReadTransport();
  const sharedCatalog = useSharedCatalogSource();
  const filter = usingModelFilter(id);
  const provider = useLoaded(
    useQuery(listSubscriptions, transport || !sharedCatalog ? skipToken : { filter }, { retry: false }),
    subscriptionItems,
  );
  const fulfillment = useFulfillmentSubscriptionList(sharedCatalog ? transport : undefined, filter);
  return sharedCatalog ? (transport ? fulfillment : provider) : { ...provider, loaded: true };
};
