import { test } from '@playwright/test';

import {
  deleteStoragePrerequisites,
  storageBlockedReason,
  storagePrerequisitesBlocked,
} from './storage_prerequisites';
import { testStep } from '../../../../../libs/test-utils/src/general/test_progress';

/** Flow tag for the prerequisite projects' step and log prefixes. */
const flow = 'vm-storage-prerequisites';

/**
 * Journey: remove exactly the run-owned Storage prerequisites the run's
 * journal records, in reverse creation order, refusing to touch anything
 * whose ownership cannot be verified (teardown for the prerequisite
 * project).
 */
test('removes verified run-owned Storage prerequisites', async ({ page }) => {
  // 1200s: login plus, per prerequisite, a verified Get and Delete (each
  // bounded by connectPost's 30s budget), a verified-absence poll
  // (waitForVerifiedAbsence's 300s budget), and the journal writes.
  test.setTimeout(1_200_000);
  // A blocked journal means this deployment never created the prerequisites;
  // skip with the same recorded reason instead of failing over resources that
  // do not exist. This is a gate, not a user action, so it stays outside the
  // steps: inside one, the skip would be logged as a failed step.
  test.skip(await storagePrerequisitesBlocked(), storageBlockedReason);
  await testStep(flow, 'Remove the verified run-owned Storage prerequisites', () =>
    deleteStoragePrerequisites(page),
  );
});
