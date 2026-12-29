import { expect, test } from '@playwright/test';
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import {
  StoragePrerequisitesBlocked,
  createStoragePrerequisites,
  storagePrerequisitesBlocked,
} from '../src/vmaas/storage/storage_prerequisites';

for (const forbidden of ['StorageTiers', 'StorageBackends', 'ComputeInstanceTemplates'] as const) {
  test(`handles ${forbidden} permission failure without masking other API failures`, async ({
    page,
  }) => {
    const directory = await mkdtemp(join(tmpdir(), 'osac-storage-prerequisites-'));
    const runDir = join(directory, 'run');
    const values: Record<string, string> = {
      OSAC_STORAGE_E2E_RUN_DIR: runDir,
      OSAC_STORAGE_E2E_RUN_TOKEN: 'test-run',
      OSAC_STORAGE_E2E_CATALOG: 'test-catalog',
      OSAC_STORAGE_E2E_DISK_IMAGE: 'test-image',
      OSAC_STORAGE_E2E_INSTANCE_TYPE: 'test-type',
      OSAC_STORAGE_E2E_TIER: 'test-tier',
      OSAC_ADMIN_USERNAME: 'test-admin',
      OSAC_ADMIN_PASSWORD: 'test-password',
      OSAC_SKIP_LOGO_CHECK: 'true',
    };
    const previous = Object.fromEntries(Object.keys(values).map((key) => [key, process.env[key]]));
    Object.assign(process.env, values);
    const requests: string[] = [];
    await page.route('**/', (route) =>
      route.fulfill({
        contentType: 'text/html',
        body: '<button aria-label="Account menu">test-admin Cloud provider admin</button>',
      }),
    );
    await page.route('**/api/fulfillment/**', (route) => {
      const url = route.request().url();
      requests.push(url);
      if (url.includes(`.${forbidden}/List`)) {
        return route.fulfill({ status: 403, json: { code: 'permission_denied' } });
      }
      if (url.includes('.ComputeInstanceTemplates/List')) {
        return route.fulfill({
          json: { items: [{ id: 'template-id', metadata: { name: 'ocp-virt-vm' } }] },
        });
      }
      return route.fulfill({ json: { items: [] } });
    });
    try {
      if (forbidden === 'ComputeInstanceTemplates') {
        await expect(createStoragePrerequisites(page)).rejects.toThrow(
          'ComputeInstanceTemplates/List returned HTTP 403',
        );
        await expect(storagePrerequisitesBlocked()).resolves.toBe(false);
      } else {
        await expect(createStoragePrerequisites(page)).rejects.toBeInstanceOf(
          StoragePrerequisitesBlocked,
        );
        await expect(storagePrerequisitesBlocked()).resolves.toBe(true);
        expect(requests.some((url) => url.endsWith('/Create'))).toBe(false);
        const journalPath = join(runDir, 'prerequisites.json');
        const journal = JSON.parse(await readFile(journalPath, 'utf8')) as {
          resources: { state: string }[];
        };
        journal.resources.push({ state: 'created' });
        await writeFile(journalPath, JSON.stringify(journal));
        await expect(storagePrerequisitesBlocked()).rejects.toThrow('contains resources');
        journal.resources = [];
        await writeFile(journalPath, JSON.stringify(journal));
        await writeFile(join(runDir, 'vm-ownership.json'), JSON.stringify({ state: 'created' }));
        await expect(storagePrerequisitesBlocked()).rejects.toThrow('VM cleanup is incomplete');
      }
    } finally {
      for (const [key, value] of Object.entries(previous)) {
        if (value === undefined) {
          delete process.env[key];
        } else {
          process.env[key] = value;
        }
      }
      await rm(directory, { recursive: true, force: true });
    }
  });
}
