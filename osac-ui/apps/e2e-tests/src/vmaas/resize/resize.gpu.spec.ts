import { expect, test } from '@playwright/test';
import { randomUUID } from 'node:crypto';

import { cleanupGpuResizeResources, confirmPossiblyCreatedVm } from './resize.gpu.cleanup';
import { expectOsacCommandSucceeded, runOsacCommand } from '../../../../../libs/osac-cli/src/cli';
import { expectComputeInstanceDeleted } from '../../../../../libs/osac-cli/src/compute_instance';
import { openAndLogin } from '../../../../../libs/test-utils/src/general/open_and_login';
import { logProgress } from '../../../../../libs/test-utils/src/general/test_progress';
import {
  createInstanceType,
  expectInstanceTypeNotToExist,
  openCreateInstanceTypePage,
} from '../../../../../libs/test-utils/src/instance_types.page';
import { openInstanceTypesPage } from '../../../../../libs/test-utils/src/main.page';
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

const gpu = { count: 1, resourceName: 'nvidia.com/A100', pciDeviceSelector: '10DE:20B0' };
const runId = randomUUID().slice(0, 8);
const vmName = `gpu-resize-${runId}`;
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
test('OSAC-7772 (TC-FR1-01, TC-FR1-04): GPU resize dropdown compatibility', async ({
  browser,
  page,
}) => {
  test.setTimeout(900_000);
  page.setDefaultTimeout(15_000);
  const tenant = tenantNameOrSkip();
  if (!tenant) {
    return;
  }
  const ownedTenant = await readTenantRunState(catalogTestRunId);
  if (!ownedTenant || ownedTenant.id !== tenant) {
    throw new Error('GPU resize setup requires the tenant created by this test run.');
  }
  const admin = await browser.newPage({
    baseURL: process.env.OSAC_UI_BASE_URL,
    ignoreHTTPSErrors: process.env.IGNORE_HTTPS_ERRORS === 'true',
  });
  const createdTypes: string[] = [];
  let vmCreationAttempted = false;
  let vmCreated = false;
  let quotaId: string | undefined;
  let testError: unknown;
  try {
    await openAndLogin(
      admin,
      '/',
      process.env.OSAC_ADMIN_USERNAME ?? '',
      process.env.OSAC_ADMIN_PASSWORD ?? '',
      'admin',
    );
    const api = '/api/fulfillment/osac.private.v1';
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
    quotaId = quotaBody.object?.id;
    if (!quotaId) {
      throw new Error('GPU quota creation did not return an ID.');
    }
    await openInstanceTypesPage(admin);
    for (const type of types) {
      await expectInstanceTypeNotToExist(admin, type.name);
      await openCreateInstanceTypePage(admin);
      createdTypes.push(type.name);
      await createInstanceType(
        admin,
        type.name,
        'Resize compatibility test',
        type.vcpus,
        type.memoryGib,
        type.gpu,
      );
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
  } catch (error) {
    testError = error;
  }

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
      const existing = await runOsacCommand(['get', 'instancetype', name, '--output', 'json']);
      expectOsacCommandSucceeded(existing, `Find GPU instance type '${name}'`);
      const items: unknown = JSON.parse(existing.stdout);
      if (!Array.isArray(items) || items.length > 0) {
        const deleted = await runOsacCommand(['delete', 'instancetype', name]);
        expectOsacCommandSucceeded(deleted, `Delete GPU instance type '${name}'`);
      }
    },
    deleteQuota: async () => {
      if (!quotaId) {
        return;
      }
      const response = await admin.request.post(
        new URL('/api/fulfillment/osac.private.v1.QuotaLimits/Delete', admin.url()).href,
        { data: { id: quotaId }, headers: { 'Connect-Protocol-Version': '1' } },
      );
      expect(response.ok(), `Delete GPU quota (HTTP ${response.status()})`).toBeTruthy();
    },
    close: () => admin.close(),
    reportRetainedType: (name) =>
      logProgress('gpu-resize', `Leaving instance type ${name} until VM deletion is confirmed.`),
  });
  if (cleanupErrors.length > 0) {
    throw new AggregateError(
      testError === undefined ? cleanupErrors : [testError, ...cleanupErrors],
      'GPU resize test or cleanup failed.',
    );
  }
  if (testError !== undefined) {
    throw testError instanceof Error
      ? testError
      : new Error('GPU resize test failed.', { cause: testError });
  }
});
