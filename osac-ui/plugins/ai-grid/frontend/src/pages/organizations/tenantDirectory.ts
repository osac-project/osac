import { createClient, type Transport } from '@connectrpc/connect';
import { useQuery as useConnectQuery } from '@connectrpc/connect-query';
import { skipToken, useQuery } from '@tanstack/react-query';
import { createContext, useContext } from 'react';
import { list } from '../../gen/ai_grid/v1/tenants_service-Tenants_connectquery';
import type { TenantsListResponse } from '../../gen/ai_grid/v1/tenants_service_pb';
import { Tenants } from '../../gen-fulfillment/osac/public/v1/tenants_service_pb';
import { loadErrorOf, useLoaded, useLoadOptions } from '../clusters/useClusters';

export type OrganizationDirectoryEntry = { id: string; name: string; tenantId?: string };
type FulfillmentDirectory = { transport: Transport; tenantOrganizationIds: Readonly<Record<string, string>> };
export const FulfillmentDirectoryContext = createContext<FulfillmentDirectory | undefined>(undefined);

const pageSize = 100;
const loadDirectory = async ({ transport, tenantOrganizationIds }: FulfillmentDirectory, signal: AbortSignal) => {
  const clients = createClient(Tenants, transport);
  const entries = new Map<string, OrganizationDirectoryEntry>();
  let offset = 0;
  while (true) {
    const { items, total, size } = await clients.list({ offset, limit: pageSize }, { signal });
    if (size !== items.length || (size === 0 && offset < total)) {
      throw new Error(
        `Invalid tenant page at offset ${offset}: received ${items.length} of ${total} tenants (size ${size}).`,
      );
    }
    for (const tenant of items) {
      const organizationId = Object.hasOwn(tenantOrganizationIds, tenant.id)
        ? tenantOrganizationIds[tenant.id]
        : undefined;
      if (organizationId) {
        entries.set(tenant.id, {
          id: organizationId,
          name: tenant.metadata?.name || tenant.id,
          tenantId: tenant.id,
        });
      }
    }
    offset += size;
    if (offset >= total) break;
  }
  const names = new Map<string, number>();
  for (const { name } of entries.values()) names.set(name, (names.get(name) ?? 0) + 1);
  return Array.from(entries, ([tenantId, entry]) => ({
    ...entry,
    name: (names.get(entry.name) ?? 0) > 1 ? `${entry.name} (${tenantId})` : entry.name,
  }));
};

const providerDirectory = (answer: TenantsListResponse | undefined): OrganizationDirectoryEntry[] =>
  answer?.items.map(({ id, metadata }) => ({ id, name: metadata?.name || id })) ?? [];

const directoryEntries = (entries: OrganizationDirectoryEntry[] | undefined) => entries ?? [];

export const useOrganizationDirectory = (enabled = true) => {
  const directory = useContext(FulfillmentDirectoryContext);
  const provider = useLoaded(
    useConnectQuery(list, enabled && !directory ? {} : skipToken, {
      ...useLoadOptions(),
      enabled: enabled && !directory,
    }),
    providerDirectory,
  );
  const query = useQuery({
    queryKey: ['ai-grid', 'fulfillment-tenant-directory', directory?.tenantOrganizationIds],
    queryFn: enabled && directory ? ({ signal }) => loadDirectory(directory, signal) : skipToken,
    ...useLoadOptions<OrganizationDirectoryEntry[]>(),
  });
  const fulfillment = useLoaded(query, directoryEntries);
  if (!directory) return { ...provider, migrated: false, known: provider.fresh && !provider.error };
  const error = loadErrorOf(false, query.error);
  return { ...fulfillment, data: error ? [] : fulfillment.data, error, migrated: true, known: false };
};

export const useVerifiedTenant = (id: string | undefined) => {
  const directory = useContext(FulfillmentDirectoryContext);
  const query = useQuery({
    queryKey: ['ai-grid', 'fulfillment-tenant', id],
    queryFn:
      directory && id
        ? async ({ signal }) => {
            const { object } = await createClient(Tenants, directory.transport).get({ id }, { signal });
            return object?.id === id;
          }
        : skipToken,
    refetchOnMount: 'always',
    retry: false,
  });
  return !!id && query.isFetchedAfterMount && query.isSuccess && query.data;
};
