import { test } from '@playwright/test';

import {
  deleteStoragePrerequisites,
  storageBlockedReason,
  storagePrerequisitesBlocked,
} from './storage_prerequisites';

test('removes verified run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(600_000);
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
  await deleteStoragePrerequisites(page);
});
