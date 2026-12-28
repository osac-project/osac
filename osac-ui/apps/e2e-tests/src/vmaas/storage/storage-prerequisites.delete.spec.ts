import { test } from '@playwright/test';

import {
  deleteStoragePrerequisites,
  storageBlockedReason,
  storagePrerequisitesBlocked,
} from './storage_prerequisites';

// Teardown for the prerequisite project: removes exactly the run-owned
// resources recorded in the journal, in reverse creation order, and refuses
// to touch anything whose ownership cannot be verified.
test('removes verified run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(600_000);
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
  await deleteStoragePrerequisites(page);
});
