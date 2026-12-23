import { test } from '@playwright/test';

import { createStoragePrerequisites } from './storage_prerequisites';

test('creates run-owned Storage prerequisites', async ({ page }) => {
  test.setTimeout(300_000);
  test.skip(
    process.env.OSAC_STORAGE_E2E_AUTO_PREREQUISITES !== 'true',
    'Automatic prerequisite setup is not enabled.',
  );
  try {
    await createStoragePrerequisites(page);
  } catch (error) {
    // The documented RBAC limitation: the provider admin lacks the
    // cloud-provider-admin rolebinding and cannot write the private API.
    // Report it as a blocked setup rather than an unhandled failure, so the
    // Not run / Blocked promise in the README holds; unexpected errors stay
    // as failures.
    if (error instanceof Error && error.message.includes('HTTP 403')) {
      test.skip(
        true,
        'Provider admin cannot access the private API (HTTP 403). ' +
          'The deployment lacks the bootstrap-admin rolebinding (OSAC-9396); ' +
          'storage prerequisites are blocked. See README for deployment requirements.',
      );
    }
    throw error;
  }
});
