import { test } from '@playwright/test';

import { deleteStoragePrerequisites } from './storage_prerequisites';

test('removes verified run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(600_000);
  test.skip(
    process.env.OSAC_STORAGE_E2E_AUTO_PREREQUISITES !== 'true',
    'Automatic prerequisite setup is not enabled.',
  );
  await deleteStoragePrerequisites(page);
});
