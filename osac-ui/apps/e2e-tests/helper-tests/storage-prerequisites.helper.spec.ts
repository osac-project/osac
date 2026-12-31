import { expect, test } from '@playwright/test';
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import {
  StoragePrerequisitesBlocked,
  createStoragePrerequisites,
  deleteStoragePrerequisites,
  storagePrerequisitesBlocked,
} from '../src/vmaas/storage/storage_prerequisites';

/**
 * Regression tests for the storage prerequisites module, against a mocked
 * fulfillment API (no cluster): the blocked gate (a 403 while listing
 * private storage config skips the suite instead of half-running it) and
 * the teardown journal contract (a deletion is journaled as pending before
 * the Delete request and stays pending until a verified not_found).
 */

/** The settings the prerequisites module requires, pointed at `runDir`. */
const prerequisiteSettings = (runDir: string): Record<string, string> => ({
  OSAC_STORAGE_E2E_RUN_DIR: runDir,
  OSAC_STORAGE_E2E_RUN_TOKEN: 'test-run',
  OSAC_STORAGE_E2E_CATALOG: 'test-catalog',
  OSAC_STORAGE_E2E_DISK_IMAGE: 'test-image',
  OSAC_STORAGE_E2E_INSTANCE_TYPE: 'test-type',
  OSAC_STORAGE_E2E_TIER: 'test-tier',
  OSAC_ADMIN_USERNAME: 'test-admin',
  OSAC_ADMIN_PASSWORD: 'test-password',
  OSAC_SKIP_LOGO_CHECK: 'true',
});

for (const forbidden of ['StorageTiers', 'StorageBackends', 'ComputeInstanceTemplates'] as const) {
  test(`handles ${forbidden} permission failure without masking other API failures`, async ({
    page,
  }) => {
    const directory = await mkdtemp(join(tmpdir(), 'osac-storage-prerequisites-'));
    const runDir = join(directory, 'run');
    const values = prerequisiteSettings(runDir);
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

test.describe('deleteStoragePrerequisites', () => {
  let directory: string;
  let runDir: string;
  let previous: Record<string, string | undefined>;

  test.beforeEach(async () => {
    directory = await mkdtemp(join(tmpdir(), 'osac-storage-prerequisites-'));
    runDir = join(directory, 'run');
    const values = prerequisiteSettings(runDir);
    previous = Object.fromEntries(Object.keys(values).map((key) => [key, process.env[key]]));
    Object.assign(process.env, values);
  });

  test.afterEach(async () => {
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) {
        delete process.env[key];
      } else {
        process.env[key] = value;
      }
    }
    await rm(directory, { recursive: true, force: true });
  });

  /** Write the run journal holding one catalog item in the given state. */
  const journalWith = async (state: 'created' | 'delete-pending'): Promise<string> => {
    const file = join(runDir, 'prerequisites.json');
    await mkdir(runDir, { mode: 0o700 });
    await writeFile(
      file,
      JSON.stringify({
        runToken: 'test-run',
        resources: [
          {
            service: '/api/fulfillment/osac.public.v1.ComputeInstanceCatalogItems',
            name: 'test-catalog',
            state,
            id: 'catalog-id',
            tenant: 'shared',
            project: '',
            creationTimestamp: '2026-01-01T00:00:00Z',
          },
        ],
      }),
    );
    return file;
  };

  test('keeps a deletion pending until the API verifies the resource is gone', async ({ page }) => {
    const file = await journalWith('created');
    let stateAtDelete: string | undefined;
    await page.route('**/', (route) =>
      route.fulfill({
        contentType: 'text/html',
        body: '<button aria-label="Account menu">test-admin Cloud provider admin</button>',
      }),
    );
    await page.route('**/api/fulfillment/**', async (route) => {
      if (route.request().url().endsWith('/Delete')) {
        // The journal is read at Delete-request time, proving the pending
        // state was persisted before the request was sent.
        const journal = JSON.parse(await readFile(file, 'utf8')) as {
          resources: { state: string }[];
        };
        stateAtDelete = journal.resources[0].state;
        await route.fulfill({ json: {} });
        return;
      }
      // The pre-delete identity check sees exactly the journaled item.
      await route.fulfill({
        json: {
          object: {
            id: 'catalog-id',
            metadata: {
              name: 'test-catalog',
              tenant: 'shared',
              project: '',
              creationTimestamp: '2026-01-01T00:00:00Z',
            },
          },
        },
      });
    });
    // The absence poll goes through page.request, which page.route cannot
    // intercept, so it fails here — exactly the unverified absence the
    // journal contract must survive without recording a deletion.
    await expect(deleteStoragePrerequisites(page)).rejects.toThrow();
    expect(stateAtDelete).toBe('delete-pending');
    const journal = JSON.parse(await readFile(file, 'utf8')) as {
      resources: { state: string }[];
    };
    expect(journal.resources[0].state).toBe('delete-pending');
  });

  test('refuses cleanup while a deletion outcome is uncertain', async ({ page }) => {
    const file = await journalWith('delete-pending');
    // A journal left by an interrupted teardown keeps everything for
    // recovery; the guard refuses before any request is made.
    await expect(deleteStoragePrerequisites(page)).rejects.toThrow('uncertain');
    const journal = JSON.parse(await readFile(file, 'utf8')) as {
      resources: { state: string }[];
    };
    expect(journal.resources[0].state).toBe('delete-pending');
  });
});
