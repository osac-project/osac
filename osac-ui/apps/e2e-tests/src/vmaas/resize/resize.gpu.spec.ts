import { type Page, expect, test } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import { cleanupGpuResizeResources, confirmPossiblyCreatedVm } from './resize.gpu.cleanup';
import { expectOsacCommandSucceeded, runOsacCommand } from '../../../../../libs/osac-cli/src/cli';
import { expectComputeInstanceDeleted } from '../../../../../libs/osac-cli/src/compute_instance';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { logProgress } from '../../../../../libs/test-utils/src/general/test_progress';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../../libs/test-utils/src/tenants.page';
import {
  expectGpuResizeOptions,
  openVmsPage,
  waitForVmDetailsStatus,
} from '../../../../../libs/test-utils/src/vms.page';
import { readTenantRunState } from '../../shared/run_state';
import {
  catalogTestData,
  catalogTestRunId,
  storageTierTestData,
  tenantNameOrSkip,
} from '../../shared/test_data';
import { readOwnedTenant } from '../../shared/vm_tenant_setup';

interface GpuResizeCleanupHandle {
  newAdminPage: () => Promise<Page>;
  run?: () => Promise<void>;
}

interface InstanceTypeResource {
  id?: string;
  metadata?: { name?: string; labels?: Record<string, string> };
}

// Playwright gives this fixture an independent timeout, so cleanup can continue
// after the test body reaches its own timeout.
const gpuResizeTest = test.extend<{ gpuResizeCleanup: GpuResizeCleanupHandle }>({
  gpuResizeCleanup: [
    async ({ browser }, use) => {
      const handle: GpuResizeCleanupHandle = {
        newAdminPage: () =>
          browser.newPage({
            baseURL: process.env.OSAC_UI_BASE_URL,
            ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
          }),
      };
      await use(handle);
      await handle.run?.();
    },
    { timeout: 300_000 },
  ],
});

const gpu = { count: 1, resourceName: 'nvidia.com/A100', pciDeviceSelector: '10DE:20B0' };
const runId = randomUUID().slice(0, 8);
const vmName = `gpu-resize-${runId}`;
const api = '/api/fulfillment/osac.private.v1';
const ownerLabel = 'e2e.osac.redhat.com/run-id';
const types = [
  { name: `gpu-small-${runId}`, vcpus: 2, memoryGib: 4, gpu },
  { name: `gpu-medium-${runId}`, vcpus: 4, memoryGib: 8, gpu },
  { name: `gpu-incompatible-${runId}`, vcpus: 2, memoryGib: 4, gpu: { ...gpu, count: 2 } },
  {
    name: `gpu-other-model-${runId}`,
    vcpus: 2,
    memoryGib: 4,
    gpu: { ...gpu, resourceName: 'nvidia.com/H100' },
  },
];

// Related to TC-FR1-01 and TC-FR1-04: verify compatible simulated GPU
// options and exclude incompatible configurations in the stopped VM resize
// dropdown. This checks the UI only; it does not submit a resize or start the VM.
// Setup creates a compute.gpu.nvidia.com/A100 quota, two compatible types,
// two incompatible types (GPU count and model), and a VM with run strategy Halted.
// Cleanup deletes the VM first, then instance types, then the quota. If VM
// deletion is unconfirmed, its current type and quota are retained for inspection.
gpuResizeTest(
  'OSAC-7772 (TC-FR1-01, TC-FR1-04): GPU resize dropdown compatibility',
  async ({ page, gpuResizeCleanup }) => {
    gpuResizeTest.setTimeout(900_000);
    page.setDefaultTimeout(15_000);
    const tenant = tenantNameOrSkip();
    if (!tenant) {
      return;
    }
    const ownedTenant = await readTenantRunState(catalogTestRunId);
    if (!ownedTenant || ownedTenant.id !== tenant) {
      throw new Error('GPU resize setup requires the tenant created by this test run.');
    }
    const admin = await gpuResizeCleanup.newAdminPage();
    const createdTypes: string[] = [];
    let vmCreationAttempted = false;
    let vmCreated = false;
    const createdResources: { quotaId?: string } = {};
    gpuResizeCleanup.run = async () => {
      const cleanupErrors = await cleanupGpuResizeResources({
        vmCreationAttempted,
        currentType: types[0].name,
        createdTypes,
        deleteVm: async () => {
          if (!vmCreated) {
            const found = await runOsacCommand([
              '--tenant',
              tenant,
              'get',
              'computeinstance',
              '--filter',
              `this.metadata.name == ${JSON.stringify(vmName)}`,
              '--output',
              'json',
            ]);
            expectOsacCommandSucceeded(found, `Find possibly created VM '${vmName}'`);
            confirmPossiblyCreatedVm(found.stdout, vmName);
          }
          const deleted = await runOsacCommand([
            '--tenant',
            tenant,
            'delete',
            'computeinstance',
            vmName,
          ]);
          expectOsacCommandSucceeded(deleted, 'Delete GPU resize test VM');
          await expectComputeInstanceDeleted(tenant, vmName);
        },
        deleteType: async (name) => {
          const listed = await admin.request.post(
            new URL(`${api}.InstanceTypes/List`, admin.url()).href,
            {
              data: { filter: `this.metadata.name == ${JSON.stringify(name)}` },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          expect(
            listed.ok(),
            `Find instance type '${name}' before cleanup (HTTP ${listed.status()}).`,
          ).toBeTruthy();
          const { items = [] } = (await listed.json()) as { items?: InstanceTypeResource[] };
          const matches = items.filter((item) => item.metadata?.name === name);
          if (matches.length === 0) {
            return;
          }
          if (
            matches.length !== 1 ||
            matches[0].metadata?.labels?.[ownerLabel] !== runId ||
            !matches[0].id
          ) {
            throw new Error(
              `Retaining instance type '${name}': its unique test ownership label could not be confirmed.`,
            );
          }
          const deleted = await admin.request.post(
            new URL(`${api}.InstanceTypes/Delete`, admin.url()).href,
            {
              data: { id: matches[0].id },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          expect(
            deleted.ok(),
            `Delete owned instance type '${name}' (HTTP ${deleted.status()}).`,
          ).toBeTruthy();
        },
        deleteQuota: async () => {
          if (!createdResources.quotaId) {
            return;
          }
          const response = await admin.request.post(
            new URL(`${api}.QuotaLimits/Delete`, admin.url()).href,
            {
              data: { id: createdResources.quotaId },
              headers: { 'Connect-Protocol-Version': '1' },
            },
          );
          expect(response.ok(), `Delete GPU quota (HTTP ${response.status()})`).toBeTruthy();
        },
        close: () => admin.close(),
        reportRetainedType: (name) =>
          logProgress(
            'gpu-resize',
            `Leaving instance type ${name} until VM deletion is confirmed.`,
          ),
      });
      if (cleanupErrors.length > 0) {
        throw new AggregateError(cleanupErrors, 'GPU resize resource cleanup failed.');
      }
    };

    await openAndLogin(
      admin,
      '/',
      process.env.OSAC_ADMIN_USERNAME ?? '',
      process.env.OSAC_ADMIN_PASSWORD ?? '',
      'admin',
    );
    await readOwnedTenant(admin, ownedTenant);
    const quotaResponse = await admin.request.post(
      new URL(`${api}.QuotaLimits/Create`, admin.url()).href,
      {
        data: {
          object: {
            metadata: { name: `gpu-resize-${runId}`, tenant },
            spec: {
              dimension: `compute.gpu.${gpu.resourceName}`,
              value: '1',
              scope: 'QUOTA_SCOPE_TENANT',
            },
          },
        },
        headers: { 'Connect-Protocol-Version': '1' },
      },
    );
    expect(quotaResponse.ok(), `Create GPU quota (HTTP ${quotaResponse.status()})`).toBeTruthy();
    const quotaBody = (await quotaResponse.json()) as { object?: { id?: string } };
    createdResources.quotaId = quotaBody.object?.id;
    if (!createdResources.quotaId) {
      throw new Error('GPU quota creation did not return an ID.');
    }

    for (const type of types) {
      const existing = await admin.request.post(
        new URL(`${api}.InstanceTypes/List`, admin.url()).href,
        {
          data: { filter: `this.metadata.name == ${JSON.stringify(type.name)}` },
          headers: { 'Connect-Protocol-Version': '1' },
        },
      );
      expect(
        existing.ok(),
        `Check instance type name '${type.name}' is available (HTTP ${existing.status()}).`,
      ).toBeTruthy();
      const existingBody = (await existing.json()) as { items?: InstanceTypeResource[] };
      if (existingBody.items?.some((item) => item.metadata?.name === type.name)) {
        throw new Error(
          `Cannot create GPU test instance type '${type.name}': the name already exists.`,
        );
      }

      // Register before Create so teardown can reconcile a request whose response is lost.
      createdTypes.push(type.name);
      const created = await admin.request.post(
        new URL(`${api}.InstanceTypes/Create`, admin.url()).href,
        {
          data: {
            object: {
              metadata: { name: type.name, labels: { [ownerLabel]: runId } },
              spec: {
                description: 'Resize compatibility test',
                vcpus: type.vcpus,
                memoryGib: type.memoryGib,
                gpu: type.gpu,
              },
            },
          },
          headers: { 'Connect-Protocol-Version': '1' },
        },
      );
      expect(
        created.ok(),
        `Create GPU test instance type '${type.name}' (HTTP ${created.status()}).`,
      ).toBeTruthy();
      const createdBody = (await created.json()) as { object?: InstanceTypeResource };
      const createdType = createdBody.object;
      const createdMetadata = createdType?.metadata;
      if (
        !createdType ||
        !createdMetadata ||
        createdMetadata.name !== type.name ||
        createdMetadata.labels?.[ownerLabel] !== runId ||
        !createdType.id
      ) {
        throw new Error(
          `Creation response did not confirm ownership of instance type '${type.name}'.`,
        );
      }
    }

    vmCreationAttempted = true;
    const create = await runOsacCommand([
      '--tenant',
      tenant,
      'create',
      'computeinstance',
      '--name',
      vmName,
      '--catalog-item',
      catalogTestData.name,
      '--instance-type',
      types[0].name,
      '--run-strategy',
      'Halted',
      '--boot-disk-storage-tier',
      storageTierTestData.name,
    ]);
    expectOsacCommandSucceeded(create, 'Create stopped simulated GPU VM');
    vmCreated = true;
    const credentials = await readTenantCredentials(tenantCredentialsFilePath(tenant));
    logProgress('gpu-resize', 'Logging in as the test tenant.');
    await openAndLogin(page, '/', credentials.username, credentials.password, 'tenant_admin');
    logProgress('gpu-resize', `Waiting for ${vmName} to stop.`);
    await openVmsPage(page);
    await waitForVmDetailsStatus(page, vmName, 'Stopped', 300_000);
    logProgress('gpu-resize', 'Checking dropdown options.');
    await expectGpuResizeOptions(
      page,
      types.slice(0, 2),
      types.slice(2).map(({ name }) => name),
    );
    logProgress(
      'gpu-resize',
      'Compatible options and incompatible exclusion verified; dialog closed.',
    );
  },
);
