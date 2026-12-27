import { test } from '@playwright/test';

import { StoragePrerequisitesBlocked, createStoragePrerequisites } from './storage_prerequisites';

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
