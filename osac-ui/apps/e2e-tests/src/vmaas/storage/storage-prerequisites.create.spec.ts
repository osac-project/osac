import { test } from '@playwright/test';

import { StoragePrerequisitesBlocked, createStoragePrerequisites } from './storage_prerequisites';

// Dependency project for the vmaas-storage suite: creates the run-owned
// catalog item, disk image and instance type the tenant VM launches use.
// Skips with the recorded reason when the deployment cannot serve them.
test('creates run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(300_000);
  try {
    await createStoragePrerequisites(page);
  } catch (error) {
    if (error instanceof StoragePrerequisitesBlocked) {
      test.skip(true, error.message);
    }
    throw error;
  }
});
