import { test } from '@playwright/test';

import { StoragePrerequisitesBlocked, createStoragePrerequisites } from './storage_prerequisites';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';

/** Flow tag for the prerequisite projects' step and log prefixes. */
const flow = 'vm-storage-prerequisites';

/**
 * Journey: create the run-owned catalog item, disk image and instance type
 * that the storage suite's tenant VM launches use, or skip with the recorded
 * reason when the deployment cannot serve them (dependency project for
 * vmaas-storage).
 */
test('creates run-owned Storage prerequisites', async ({ page }) => {
  // 300s: login plus the sequential create and publish calls, each bounded by
  // connectPost's 30s budget.
  test.setTimeout(300_000);
  try {
    await testStep(flow, 'Create the run-owned Storage prerequisites', () =>
      createStoragePrerequisites(page),
    );
  } catch (error) {
    if (error instanceof StoragePrerequisitesBlocked) {
      test.skip(true, error.message);
    }
    throw error;
  }
});
