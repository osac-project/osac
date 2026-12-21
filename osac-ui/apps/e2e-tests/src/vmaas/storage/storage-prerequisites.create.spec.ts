import { test } from '@playwright/test';

import { createStoragePrerequisites } from './storage_prerequisites';

test('creates run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(300_000);
  test.skip(
    process.env.OSAC_STORAGE_E2E_AUTO_PREREQUISITES !== 'true',
    'Automatic prerequisite setup is not enabled.',
  );
  await createStoragePrerequisites(page);
});
