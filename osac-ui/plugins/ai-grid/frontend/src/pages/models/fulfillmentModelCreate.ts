import { type MessageInitShape } from '@bufbuild/protobuf';
import { Code, ConnectError, type Transport } from '@connectrpc/connect';
import { callUnaryMethod } from '@connectrpc/connect-query';
import {
  listLocations,
  listPlacementClusters,
} from '../../gen-fulfillment/osac/public/v1/models_service-Models_connectquery';
import type { ModelsCreateRequestSchema } from '../../gen-fulfillment/osac/public/v1/models_service_pb';
import { ModelRolloutStrategy } from '../../gen-fulfillment/osac/public/v1/model_type_pb';
import { z } from '../../validation/zod';
import { withRuntimeArgs } from './fields/runtimeArgs';
import { namedPlacement, requestsOf, type ModelInput } from './modelRequests';
import { DESCRIPTION, DISPLAY_NAME } from './modelView';

const uniquePlacementNames = (names: string[]) => {
  const seen = new Set<string>();
  const duplicates = new Set<string>();
  for (const name of names) {
    if (seen.has(name)) duplicates.add(name);
    seen.add(name);
  }
  if (duplicates.size > 0) {
    throw new ConnectError(
      `Placement requires unique cluster names. The service returned duplicate names for ${[...duplicates].sort().join(', ')}.`,
      Code.FailedPrecondition,
    );
  }
  return names;
};

export const loadFulfillmentPlacementClusters = async (transport: Transport, signal?: AbortSignal) => {
  try {
    const { clusters } = await callUnaryMethod(transport, listPlacementClusters, {}, { signal });
    return uniquePlacementNames(clusters);
  } catch (error) {
    if (ConnectError.from(error).code !== Code.Unimplemented) throw error;
    const { locations } = await callUnaryMethod(transport, listLocations, {}, { signal });
    return uniquePlacementNames(locations);
  }
};

export const fulfillmentCreateRequestOf = (input: ModelInput): MessageInitShape<typeof ModelsCreateRequestSchema> => ({
  object: {
    id: input.name,
    metadata: {
      name: input.name,
      annotations: {
        ...(input.displayName.trim() ? { [DISPLAY_NAME]: input.displayName.trim() } : {}),
        ...(input.description ? { [DESCRIPTION]: input.description } : {}),
      },
    },
    spec: {
      model: { uri: input.modelUri },
      runtime: input.runtime,
      ...(input.scaling ? { scaling: { keda: true, ...input.scaling } } : { replicas: input.replicas }),
      main: {
        image: input.runtimeImage.trim(),
        requests: requestsOf(input),
        env: withRuntimeArgs(input.env, input.runtimeArgs),
      },
      router: { scheduler: true, managedRoute: true },
      placement: namedPlacement(input.clusters),
      rollout: { strategy: ModelRolloutStrategy.ALL },
    },
  },
});

export type ModelScalingFieldsValue = { minReplicas: string; maxReplicas: string; triggers: string };

const triggersSchema = z
  .array(
    z.strictObject({
      type: z
        .string()
        .trim()
        .regex(/^[a-z0-9][a-z0-9-]*$/),
      metadata: z.record(z.string().min(1), z.string()),
    }),
  )
  .min(1);

export const modelScalingOf = (value: ModelScalingFieldsValue): ModelInput['scaling'] => {
  const minReplicas = Number(value.minReplicas);
  const maxReplicas = Number(value.maxReplicas);
  if (
    !/^\d+$/.test(value.minReplicas) ||
    !/^\d+$/.test(value.maxReplicas) ||
    minReplicas < 1 ||
    maxReplicas > 99 ||
    minReplicas > maxReplicas
  ) {
    return undefined;
  }
  let raw: unknown;
  try {
    raw = JSON.parse(value.triggers);
  } catch {
    return undefined;
  }
  const triggers = triggersSchema.safeParse(raw);
  return triggers.success ? { minReplicas, maxReplicas, triggers: triggers.data } : undefined;
};
