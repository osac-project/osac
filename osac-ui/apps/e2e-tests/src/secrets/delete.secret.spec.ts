import { test } from '@playwright/test';

import { loginForSecrets, resolveSecretIdentity } from './identity';
import { createdSecrets, forgetCreatedSecret } from './secret_run_state';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { deleteSecretIfPresent } from '../../../../libs/test-utils/src/secrets.page';

test('removes only the secrets this run recorded', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'secret-delete';
  const identity = resolveSecretIdentity();
  const recorded = createdSecrets();

  if (recorded.length === 0) {
    logProgress(flow, 'No secret was recorded by this instance; nothing to delete.');
    return;
  }

  await testStep(flow, 'Log in as the tenant user', () => loginForSecrets(page, identity));

  // One failing entry must not stop the rest: entries are dropped only when
  // they were deleted or confirmed absent, so a failed one stays recorded for
  // the next teardown run.
  const failures: string[] = [];
  for (const secret of recorded) {
    try {
      await testStep(flow, `Delete "${secret.name}" (${secret.id})`, () =>
        deleteSecretIfPresent(page, secret.name, secret.id),
      );
      forgetCreatedSecret(secret.name);
    } catch (error) {
      failures.push(
        `"${secret.name}" (${secret.id}): ${
          error instanceof Error ? error.message : 'unknown error'
        }`,
      );
    }
  }

  if (failures.length > 0) {
    throw new Error(
      `Cleanup could not delete ${failures.length} recorded secret(s); they stay recorded for the next teardown run. ${failures.join('; ')}`,
    );
  }
  logProgress(flow, 'Recorded secrets were removed.');
});
