import { type Page, expect, test } from '@playwright/test';

import { prepareVmTenant } from '../src/shared/vm_tenant_setup';

const owned = { id: 'test-tenant', creationTimestamp: '2026-01-01T00:00:00Z' };

const response = (status: number, body: unknown) => ({
  ok: () => status >= 200 && status < 300,
  status: () => status,
  json: () => Promise.resolve(body),
  dispose: async () => {},
});

test('creates only tenant-scoped quotas and waits for default networking', async () => {
  const quotas: {
    object: {
      metadata: { name: string; tenant: string };
      spec: { dimension: string; scope: string; value: string };
    };
  }[] = [];
  let readinessReads = 0;
  let signals = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string, options: { data: unknown }) => {
        if (url.endsWith('.Tenants/Get')) {
          if (signals > 0) {
            readinessReads += 1;
          }
          return response(200, {
            object: {
              id: owned.id,
              metadata: { creationTimestamp: owned.creationTimestamp },
              status: {
                conditions: [
                  {
                    type: 'TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY',
                    status:
                      signals > 0 && readinessReads > 1
                        ? 'CONDITION_STATUS_TRUE'
                        : 'CONDITION_STATUS_FALSE',
                  },
                ],
              },
            },
          });
        }
        if (url.endsWith('.Tenants/Signal')) {
          expect(quotas).toHaveLength(7);
          expect(options.data).toEqual({ id: owned.id });
          signals += 1;
          return response(200, {});
        }
        expect(url).toBe('http://example.test/api/fulfillment/osac.private.v1.QuotaLimits/Create');
        quotas.push(options.data as (typeof quotas)[number]);
        return response(200, {});
      },
    },
  } as unknown as Page;

  await prepareVmTenant(page, owned, 'test-tier', 5_000);

  expect(readinessReads).toBe(2);
  expect(signals).toBe(1);
  expect(quotas.map(({ object }) => object.spec.dimension)).toEqual([
    'network.virtual_networks',
    'network.nat_gateways',
    'network.external_ips',
    'compute.vcpus',
    'compute.memory_gib',
    'storage.volumes',
    'storage.test-tier.gib',
  ]);
  for (const [index, { object }] of quotas.entries()) {
    expect(object.metadata.tenant).toBe(owned.id);
    expect(object.metadata.name).toBe(`ui-vm-e2e-${index + 1}`);
    expect(object.spec.scope).toBe('QUOTA_SCOPE_TENANT');
    expect(object.spec.value).toBe('10000');
  }
});

test('reports the last networking condition when readiness times out', async () => {
  let signaled = false;
  let readinessReads = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string) => {
        if (url.endsWith('.Tenants/Get')) {
          if (signaled) readinessReads += 1;
          return response(200, {
            object: {
              id: owned.id,
              metadata: { creationTimestamp: owned.creationTimestamp },
              status: {
                conditions: [
                  {
                    type: 'TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY',
                    status: 'CONDITION_STATUS_FALSE',
                    reason: readinessReads > 1 ? 'ResourceFailed' : 'ResourcesPending',
                    message: readinessReads > 1 ? 'No pool capacity' : 'Waiting for networking',
                  },
                ],
              },
            },
          });
        }
        if (url.endsWith('.Tenants/Signal')) signaled = true;
        return response(200, {});
      },
    },
  } as unknown as Page;

  await expect(prepareVmTenant(page, owned, 'test-tier', 5_000)).rejects.toThrow(
    /ResourceFailed[\s\S]*No pool capacity/,
  );
  expect(readinessReads).toBeGreaterThan(1);
});

test('does not signal a tenant replaced after quota creation', async () => {
  let reads = 0;
  let signals = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string) => {
        if (url.endsWith('.Tenants/Get')) {
          reads += 1;
          return response(200, {
            object: {
              id: owned.id,
              metadata: {
                creationTimestamp: reads > 7 ? '2026-02-01T00:00:00Z' : owned.creationTimestamp,
              },
            },
          });
        }
        if (url.endsWith('.Tenants/Signal')) signals += 1;
        return response(200, {});
      },
    },
  } as unknown as Page;

  await expect(prepareVmTenant(page, owned, 'test-tier')).rejects.toThrow(
    'The current tenant does not match the tenant created by this run.',
  );
  expect(signals).toBe(0);
});

test('reports failure to signal tenant reconciliation', async () => {
  let quotaCreates = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string) => {
        if (url.endsWith('.Tenants/Get')) {
          return response(200, {
            object: { id: owned.id, metadata: { creationTimestamp: owned.creationTimestamp } },
          });
        }
        if (url.endsWith('.Tenants/Signal')) return response(403, {});
        quotaCreates += 1;
        return response(200, {});
      },
    },
  } as unknown as Page;

  await expect(prepareVmTenant(page, owned, 'test-tier')).rejects.toThrow(
    'Could not signal the test tenant for reconciliation (HTTP 403).',
  );
  expect(quotaCreates).toBe(7);
});

test('does not create quotas for a replaced tenant', async () => {
  let quotaCreates = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string) => {
        if (url.endsWith('.Tenants/Get')) {
          return response(200, {
            object: { id: owned.id, metadata: { creationTimestamp: '2026-02-01T00:00:00Z' } },
          });
        }
        quotaCreates += 1;
        return response(200, {});
      },
    },
  } as unknown as Page;

  await expect(prepareVmTenant(page, owned, 'test-tier')).rejects.toThrow(
    'The current tenant does not match the tenant created by this run.',
  );
  expect(quotaCreates).toBe(0);
});

test('fails without overwriting an existing tenant quota', async () => {
  let quotaCreates = 0;
  const page = {
    url: () => 'http://example.test/admin/tenants',
    request: {
      post: (url: string) => {
        if (url.endsWith('.Tenants/Get')) {
          return response(200, {
            object: { id: owned.id, metadata: { creationTimestamp: owned.creationTimestamp } },
          });
        }
        quotaCreates += 1;
        return response(409, {});
      },
    },
  } as unknown as Page;

  await expect(prepareVmTenant(page, owned, 'test-tier')).rejects.toThrow(
    'Could not create test tenant quota for network.virtual_networks (HTTP 409).',
  );
  expect(quotaCreates).toBe(1);
});
