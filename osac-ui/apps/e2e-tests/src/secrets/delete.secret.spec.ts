import { test } from '@playwright/test';

import { loginForSecrets, resolveSecretIdentity } from './identity';
import { createdSecrets, forgetCreatedSecrets } from './secret_run_state';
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

  for (const secret of recorded) {
    await testStep(flow, `Delete "${secret.name}" (${secret.id})`, () =>
      deleteSecretIfPresent(page, secret.name, secret.id),
    );
  }

  forgetCreatedSecrets();
  logProgress(flow, 'Recorded secrets were removed.');
});
