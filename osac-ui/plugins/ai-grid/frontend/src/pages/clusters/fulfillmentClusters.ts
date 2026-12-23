import { create } from '@bufbuild/protobuf';
import { timestampDate } from '@bufbuild/protobuf/wkt';
import { Code, ConnectError, createClient, type Transport } from '@connectrpc/connect';
import { ClusterGPUsSchema } from '../../gen/ai_grid/v1/managed_cluster_type_pb';
import { ClusterType, type WorkloadCluster } from '../../gen-fulfillment/osac/private/v1/workload_cluster_type_pb';
import { WorkloadClusters } from '../../gen-fulfillment/osac/private/v1/workload_clusters_service_pb';
import { clusterStates, LABEL_ENABLED, LABEL_LOCATION, LABEL_ROLE, type ClusterView } from './clusterView';

export const fulfillmentClustersKey = ['ai-grid', 'fulfillment', 'clusters'];

const isSpoke = (object: WorkloadCluster) => object.spec?.clusterTypes.includes(ClusterType.MAAS_SPOKE);
const labelsPath = 'spec.maas_spoke_config.managed_cluster.labels';
const SPOKE_RPC_TIMEOUT_MS = 30_000;
const nonEmpty = (values: Record<string, string> | undefined) =>
  values && Object.keys(values).length > 0 ? values : undefined;

export const toSpokeView = (object: WorkloadCluster): ClusterView => {
  const spec = object.spec?.maasSpokeConfig;
  const managed = object.status?.maasSpokeStatus?.managedCluster;
  const location = managed?.location;
  const capacity = nonEmpty(managed?.capacity);
  const gpuCapacity = capacity ? (capacity['nvidia.com/gpu'] ?? '0') : undefined;
  const aiGridEnabled = managed?.aiGridMember ?? false;
  const observed =
    managed && (managed.state || aiGridEnabled || managed.role || managed.locationLabel) ? managed : undefined;
  const conditions = object.status?.conditions;
  const condition = conditions?.find(({ type }) => type === 'LabelsReconciled');
  const unreachable = conditions?.find(({ type, status }) => type === 'Unreachable' && status === 'True');
  const available = conditions?.find(({ type }) => type === 'Available');
  // The private contract uses the same lifecycle values as the provider contract.
  const lastHealth = clusterStates[managed?.state ?? 0] ?? { status: 'Unknown' };
  const lostAvailability = lastHealth.status === 'Ready' && available?.status !== 'True' ? available : undefined;
  const lifecycle =
    unreachable || lostAvailability?.status === 'Unknown'
      ? { status: 'Unknown' as const }
      : lostAvailability?.status === 'False'
        ? { status: 'Unavailable' as const }
        : lastHealth;
  return {
    ...lifecycle,
    name: spec?.managedCluster?.name || object.metadata?.name || object.id,
    registration: {
      id: object.id,
      hubId: spec?.maasHub?.id || undefined,
      observedLabels: observed && {
        [LABEL_ENABLED]: String(aiGridEnabled),
        [LABEL_ROLE]: observed.role,
        [LABEL_LOCATION]: observed.locationLabel,
      },
      reconciliation: condition && { status: condition.status, reason: condition.reason, message: condition.message },
      provisioning: managed?.provisioning,
      monitoringClaims: {
        ...(managed?.platform && { 'platform.open-cluster-management.io': managed.platform }),
        ...(managed?.openshiftVersionClaim && { 'version.openshift.io': managed.openshiftVersionClaim }),
        ...(managed?.monitoringApiServerUrl && { 'apiserverurl.openshift.io': managed.monitoringApiServerUrl }),
      },
    },
    statusMessage: unreachable?.message || lostAvailability?.message || managed?.stateMessage || undefined,
    aiGridEnabled,
    provisioningStatus:
      !observed || (aiGridEnabled && !observed.provisioning)
        ? 'Unknown'
        : !aiGridEnabled
          ? 'Not provisioned'
          : observed.provisioning === 'Compliant'
            ? 'Provisioned'
            : 'Provisioning',
    location: managed?.locationLabel || undefined,
    site: managed?.site || undefined,
    siteName: location?.siteName || undefined,
    region: location?.region || undefined,
    ...(location?.latitude !== undefined && location.longitude !== undefined
      ? { latitude: location.latitude, longitude: location.longitude }
      : {}),
    locationSource:
      location?.source === 'ANNOTATIONS'
        ? 'annotations'
        : location?.source === 'CLOUD_REGION'
          ? 'cloud region'
          : 'none',
    locationProblem: location?.problem || undefined,
    openshiftVersion: managed?.openshiftVersion || undefined,
    consoleUrl: managed?.consoleUrl || undefined,
    kubernetesVersion: managed?.kubernetesVersion || undefined,
    platform: managed?.platform || undefined,
    product: managed?.product || undefined,
    capacity,
    allocatable: nonEmpty(managed?.allocatable),
    gpuCapacity: gpuCapacity && /^\d+$/.test(gpuCapacity) ? Number(gpuCapacity) : undefined,
    gpus:
      managed?.gpus &&
      create(ClusterGPUsSchema, {
        total: managed.gpus.total,
        nodeCount: managed.gpus.nodeCount,
        configurations: managed.gpus.configurations.map(({ product, memoryMib, gpusPerNode, nodeCount, sharing }) => ({
          product,
          memoryMib,
          gpusPerNode,
          nodeCount,
          sharing: sharing && {
            strategy: sharing.strategy,
            replicas: sharing.replicas,
            migStrategy: sharing.migStrategy,
          },
        })),
        nodes: managed.gpus.nodes.map((node) => ({
          name: node.name,
          vendor: node.vendor,
          product: node.product,
          count: node.count,
          memoryMib: node.memoryMib,
          family: node.family,
          computeCapability: node.computeCapability,
          driverVersion: node.driverVersion,
          cudaRuntimeVersion: node.cudaRuntimeVersion,
          instanceType: node.instanceType,
          ready: node.ready,
          sharing: node.sharing && {
            strategy: node.sharing.strategy,
            replicas: node.sharing.replicas,
            migStrategy: node.sharing.migStrategy,
          },
        })),
      }),
    creationTimestamp: managed?.creationTimestamp && timestampDate(managed.creationTimestamp).toISOString(),
    labels: spec?.managedCluster?.labels ?? {},
    version: object.metadata?.version ?? 0,
  };
};

export const listSpokes = async (transport: Transport, signal?: AbortSignal): Promise<ClusterView[]> => {
  const client = createClient(WorkloadClusters, transport);
  const spokes = new Map<string, ClusterView>();
  const limit = 100;
  for (let offset = 0; ;) {
    const { items, total } = await client.list(
      { offset, limit, filter: `${ClusterType.MAAS_SPOKE} in this.spec.cluster_types` },
      { signal, timeoutMs: SPOKE_RPC_TIMEOUT_MS },
    );
    for (const item of items) if (isSpoke(item)) spokes.set(item.id, toSpokeView(item));
    offset += items.length;
    if (!items.length || (total > 0 ? offset >= total : items.length < limit)) return [...spokes.values()];
  }
};

export const getSpoke = async (transport: Transport, id: string, signal?: AbortSignal) => {
  const { object } = await createClient(WorkloadClusters, transport).get(
    { id },
    { signal, timeoutMs: SPOKE_RPC_TIMEOUT_MS },
  );
  if (object?.id !== id) throw new ConnectError(`Invalid response for cluster registration ${id}.`, Code.DataLoss);
  if (!isSpoke(object)) throw new ConnectError('MaaS spoke registration not found.', Code.NotFound);
  return toSpokeView(object);
};

export const updateSpokeLabels = async (transport: Transport, cluster: ClusterView, labels: Record<string, string>) => {
  const id = cluster.registration?.id;
  if (!id || cluster.version <= 0) {
    throw new ConnectError('Reload the cluster to get its current registration and version.', Code.FailedPrecondition);
  }
  if (labels[LABEL_ENABLED] !== 'true' && (cluster.aiGridEnabled || cluster.labels[LABEL_ENABLED] === 'true')) {
    throw new ConnectError(
      'Removing a cluster from the AI grid through Fulfillment is unavailable.',
      Code.FailedPrecondition,
    );
  }
  const desiredRole = cluster.labels[LABEL_ROLE];
  const existingRole = desiredRole || cluster.registration?.observedLabels?.[LABEL_ROLE];
  if (existingRole && labels[LABEL_ROLE] !== desiredRole && labels[LABEL_ROLE] !== existingRole) {
    throw new ConnectError(
      'Changing the role of an AI grid cluster through Fulfillment is unavailable.',
      Code.FailedPrecondition,
    );
  }
  const { object } = await createClient(WorkloadClusters, transport).update(
    {
      object: { id, metadata: { version: cluster.version }, spec: { maasSpokeConfig: { managedCluster: { labels } } } },
      updateMask: { paths: [labelsPath] },
      lock: true,
    },
    { timeoutMs: SPOKE_RPC_TIMEOUT_MS },
  );
  if (object?.id !== id || !isSpoke(object)) {
    throw new ConnectError(`Unable to confirm the update for cluster registration ${id}.`, Code.Unavailable);
  }
  return toSpokeView(object);
};
