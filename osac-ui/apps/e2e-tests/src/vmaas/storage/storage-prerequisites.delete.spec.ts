import { test } from '@playwright/test';

import { deleteStoragePrerequisites } from './storage_prerequisites';

test('removes verified run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(600_000);
  await deleteStoragePrerequisites(page);
});
