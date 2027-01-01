import { expect, test } from '@playwright/test';

import { loginForSecrets, resolveSecretIdentity } from './identity';
import { forgetCreatedSecret, recordCreatedSecret } from './secret_run_state';
import { windowsUserDataSecretName, windowsUserDataXml } from './secret_test_data';
import { countMatchingRequests } from '../../../../libs/test-utils/src/general/request_count';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';
import {
  SECRET_CREATE_REQUEST,
  backToSecretsList,
  createWindowsSecretByPaste,
  deleteSecretFromDetails,
  deleteSecretIfPresent,
  expectSecretListedWithType,
  expectSecretNotListed,
  expectWindowsSecretDetails,
  openCreateSecretWizard,
  openSecretFromList,
  openSecretsListPage,
  revealAndHideSecretValue,
  waitForSecretsList,
} from '../../../../libs/test-utils/src/secrets.page';

/**
 * Journey: create a Windows user-data Secret by pasting the answer file, inspect
 * it (type, key, masked value, explicit reveal), find it in the list with its
 * label, and delete it. No VM, image or provider is involved.
 */
test('creates, inspects, lists and deletes a Windows user-data secret', async ({ page }) => {
  test.setTimeout(300_000);
  const flow = 'secret-windows-user-data';
  const name = windowsUserDataSecretName;
  const identity = resolveSecretIdentity();
  let id: string | undefined;
  let deleted = false;

  // Keep a recorded id from an interrupted run out of the way before recreating.
  forgetCreatedSecret(name);

  try {
    await testStep(flow, 'Log in as the tenant user', () => loginForSecrets(page, identity));
    await testStep(flow, 'Open Secrets', () => openSecretsListPage(page));
    await testStep(flow, `Verify "${name}" does not exist`, () =>
      expectSecretNotListed(page, name),
    );

    await testStep(flow, 'Open the create secret wizard', () => openCreateSecretWizard(page));
    const createRequests = countMatchingRequests(page, SECRET_CREATE_REQUEST);

    id = await testStep(flow, `Create "${name}" as Windows user data by pasting the XML`, () =>
      createWindowsSecretByPaste(page, { name, xml: windowsUserDataXml }),
    );
    recordCreatedSecret(name, id);
    // Assert navigation only after the id is recorded, so a redirect failure
    // cannot orphan the created Secret.
    await testStep(flow, 'Confirm the browser opened the new secret page', () =>
      expect(page).toHaveURL(new RegExp(`/secrets/${id as string}(?:\\?.*)?$`)),
    );
    await testStep(flow, 'Verify exactly one Create request was sent', () =>
      Promise.resolve(expect(createRequests()).toBe(1)),
    );

    await testStep(flow, 'Verify details show the type, key and a masked value', () =>
      expectWindowsSecretDetails(page, name),
    );
    await testStep(flow, 'Reveal the value, compare it exactly, then hide it', () =>
      revealAndHideSecretValue(page, windowsUserDataXml),
    );

    await testStep(flow, 'Verify the list shows the type label', async () => {
      await backToSecretsList(page);
      await expectSecretListedWithType(page, name, 'Windows user data');
    });

    await testStep(flow, 'Delete the secret from its details page', async () => {
      await openSecretFromList(page, name);
      await deleteSecretFromDetails(page, name, id as string);
      deleted = true;
    });

    await testStep(flow, 'Verify the secret is gone from the list', async () => {
      await waitForSecretsList(page);
      await expectSecretNotListed(page, name);
    });
  } finally {
    // Best effort: remove only the id this run recorded if the journey stopped early.
    if (id && !deleted) {
      try {
        await deleteSecretIfPresent(page, name, id);
      } catch (error) {
        logProgress(
          flow,
          `Cleanup could not delete the recorded secret; the teardown will retry: ${
            error instanceof Error ? error.message : 'unknown error'
          }`,
        );
      }
    }
  }
});
