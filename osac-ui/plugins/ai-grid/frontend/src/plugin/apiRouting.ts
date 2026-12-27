import { Code, ConnectError, type Interceptor } from '@connectrpc/connect';
import { unconfirmedWriteBlock, type WriteSubject } from '../notifications/writeText';
import { mixedModelDeletionReason } from '../pages/models/modelReadTransport';
import { z } from '../validation/zod';

const service = z.enum(['provider', 'fulfillment']).default('provider');
const resourceGroup = z.enum(['tenants', 'models', 'subscriptions', 'clusters']);
const apiRouting = z.strictObject({
  tenants: service,
  models: service,
  subscriptions: service,
  clusters: service,
  writesPaused: z.array(resourceGroup).default([]),
  tenantOrganizationIds: z.record(z.string().min(1), z.string().min(1)).default({}),
});

export type ApiRouting = z.output<typeof apiRouting>;
type Group = z.output<typeof resourceGroup>;
type Service = ApiRouting[Group];
export const groupForWrite = { model: 'models', subscription: 'subscriptions', cluster: 'clusters' } as const;
export const writesArePaused = (routing: ApiRouting, group: Group) =>
  routing.writesPaused.includes(group) || (group === 'subscriptions' && routing.models !== routing.subscriptions);

export const publicSubscriptionsWritable = (routing: ApiRouting) =>
  import.meta.env.DEV &&
  routing.subscriptions === 'fulfillment' &&
  routing.models === 'fulfillment' &&
  routing.tenants === 'fulfillment' &&
  !writesArePaused(routing, 'subscriptions');

const rpcGroup: Readonly<Record<string, Group | undefined>> = {
  Tenants: 'tenants',
  Models: 'models',
  Subscriptions: 'subscriptions',
  Clusters: 'clusters',
  WorkloadClusters: 'clusters',
};

export const guardApiRouting =
  (routing: ApiRouting, service: Service, hasUnconfirmedWrite?: (subject: WriteSubject) => boolean): Interceptor =>
  (next) =>
  async (request) => {
    const group = rpcGroup[request.service.name];
    if (group) {
      if (routing[group] !== service) {
        throw new ConnectError(`The selected API does not support this ${group} workflow.`, Code.Unimplemented);
      }
      const read = request.method.name.startsWith('Get') || request.method.name.startsWith('List');
      if (!read) {
        if (group === 'models' && request.method.name === 'Delete' && routing.models !== routing.subscriptions) {
          throw new ConnectError(mixedModelDeletionReason, Code.FailedPrecondition);
        }
        // Model and subscription writes check before starting their own pending record in submitWrite.
        if (group === 'clusters' && hasUnconfirmedWrite?.('cluster')) {
          throw new ConnectError(unconfirmedWriteBlock('cluster'), Code.FailedPrecondition);
        }
        const publicWrite =
          import.meta.env.DEV &&
          (group === 'models' || (group === 'subscriptions' && publicSubscriptionsWritable(routing))) &&
          ['Create', 'Update', 'Delete'].includes(request.method.name);
        const clusterUpdate = group === 'clusters' && request.method.name === 'Update';
        if (writesArePaused(routing, group) || (service === 'fulfillment' && !publicWrite && !clusterUpdate)) {
          throw new ConnectError(`Writes to ${group} are paused.`, Code.FailedPrecondition);
        }
      }
    }
    return next(request);
  };

export const parseApiRouting = (config: string | undefined): ApiRouting => {
  let value: unknown;
  try {
    value = JSON.parse(config || '{}');
  } catch {
    throw new Error('The API routing configuration must be a JSON object.');
  }
  const result = apiRouting.safeParse(value);
  if (!result.success) {
    throw new Error('Check the resource groups, API sources, and paused writes in the API routing configuration.');
  }
  const { tenants, models, subscriptions, tenantOrganizationIds } = result.data;
  if ([tenants, models, subscriptions].includes('fulfillment') && !import.meta.env.DEV) {
    throw new Error('The selected Fulfillment APIs are unavailable for this deployment.');
  }
  if (tenants === 'fulfillment') {
    const organizationIds = Object.values(tenantOrganizationIds);
    if (!organizationIds.length || new Set(organizationIds).size !== organizationIds.length) {
      throw new Error('Configure a one-to-one mapping between OSAC tenant IDs and AI grid organization IDs.');
    }
  }
  return result.data;
};
