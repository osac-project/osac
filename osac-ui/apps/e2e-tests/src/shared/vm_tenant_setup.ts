import { type Page, expect } from '@playwright/test';

import type { TenantIdentity } from '../../../../libs/test-utils/src/tenants.page';

interface TenantStatus {
  id?: string;
  metadata?: { creationTimestamp?: string };
  status?: { conditions?: { type?: string; status?: string; reason?: string; message?: string }[] };
}

const privateApi = '/api/fulfillment/osac.private.v1';

export const readOwnedTenant = async (page: Page, owned: TenantIdentity): Promise<TenantStatus> => {
  const response = await page.request.post(new URL(`${privateApi}.Tenants/Get`, page.url()).href, {
    data: { id: owned.id },
    headers: { 'Connect-Protocol-Version': '1' },
  });
  try {
    if (!response.ok()) {
      throw new Error(`Could not read the test tenant (HTTP ${response.status()}).`);
    }
    const { object } = (await response.json()) as { object?: TenantStatus };
    if (object?.id !== owned.id || object.metadata?.creationTimestamp !== owned.creationTimestamp) {
      throw new Error('The current tenant does not match the tenant created by this run.');
    }
    return object;
  } finally {
    await response.dispose();
  }
};

/** Prepare only the tenant created by this run; its quota overrides are deleted with the tenant. */
export const prepareVmTenant = async (
  page: Page,
  owned: TenantIdentity,
  storageTierName: string,
  timeout = 300_000,
): Promise<void> => {
  const dimensions = [
    'network.virtual_networks',
    'network.nat_gateways',
    'network.external_ips',
    'compute.vcpus',
    'compute.memory_gib',
    'storage.volumes',
    `storage.${storageTierName}.gib`,
  ];
  for (const [index, dimension] of dimensions.entries()) {
    await readOwnedTenant(page, owned);
    const response = await page.request.post(
      new URL(`${privateApi}.QuotaLimits/Create`, page.url()).href,
      {
        data: {
          object: {
            metadata: { name: `ui-vm-e2e-${index + 1}`, tenant: owned.id },
            spec: { dimension, value: '10000', scope: 'QUOTA_SCOPE_TENANT' },
          },
        },
        headers: { 'Connect-Protocol-Version': '1' },
      },
    );
    try {
      if (!response.ok()) {
        throw new Error(
          `Could not create test tenant quota for ${dimension} (HTTP ${response.status()}).`,
        );
      }
    } finally {
      await response.dispose();
    }
  }

  // Quota changes do not trigger tenant reconciliation; request one after all
  // tenant overrides exist so default networking can be retried.
  await readOwnedTenant(page, owned);
  const signal = await page.request.post(new URL(`${privateApi}.Tenants/Signal`, page.url()).href, {
    data: { id: owned.id },
    headers: { 'Connect-Protocol-Version': '1' },
  });
  try {
    if (!signal.ok()) {
      throw new Error(
        `Could not signal the test tenant for reconciliation (HTTP ${signal.status()}).`,
      );
    }
  } finally {
    await signal.dispose();
  }

  await expect
    .poll(
      async () => {
        const tenant = await readOwnedTenant(page, owned);
        const condition = tenant.status?.conditions?.find(
          ({ type }) => type === 'TENANT_CONDITION_TYPE_DEFAULT_NETWORKING_READY',
        );
        const ready = condition?.status === 'CONDITION_STATUS_TRUE';
        // Playwright includes the last polled value in its timeout error.
        return `${ready ? 'ready' : 'not ready'}: ${JSON.stringify(condition ?? null)}`;
      },
      {
        message: `Wait for default networking for tenant "${owned.id}"`,
        timeout,
        intervals: [1_000, 2_000, 5_000],
      },
    )
    .toMatch(/^ready:/);
};
