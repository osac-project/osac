import { expect, test } from '@playwright/test';

import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { logProgress, testStep } from '../../../../libs/test-utils/src/general/test_progress';

const requireEnv = (name: string): string => {
  const value = process.env[name];
  if (!value) {
    throw new Error(`${name} must be set for the MCP Secret-resume browser journey.`);
  }
  return value;
};

test('creates a Secret through the existing wizard', async ({ page }) => {
  test.setTimeout(180_000);

  const secretName = requireEnv('OSAC_SECRET_RESUME_NAME');
  const secretValue = requireEnv('OSAC_SECRET_RESUME_VALUE');
  const username = requireEnv('OSAC_SECRET_RESUME_USERNAME');
  const password = requireEnv('OSAC_SECRET_RESUME_PASSWORD');
  const flow = 'mcp-secret-create';

  logProgress(flow, `Starting flow for "${secretName}".`);

  await testStep(flow, 'Log in as the Secret owner', () =>
    openAndLogin(page, '/', username, password, 'tenant_admin'),
  );

  await testStep(flow, 'Open the existing Secret create wizard', async () => {
    await page.goto('/secrets/create');
    await expect(page.getByRole('heading', { name: 'Create secret' })).toBeVisible();
  });

  await testStep(flow, 'Complete the Secret General step', async () => {
    await page.getByRole('textbox', { name: 'Name' }).fill(secretName);
    await page.getByRole('button', { name: 'Next' }).click();
    await expect(page.getByRole('heading', { name: 'Secret data' })).toBeVisible();
  });

  await testStep(flow, 'Enter the Secret value outside the model host', async () => {
    await page.getByRole('textbox', { name: 'Key' }).fill('value');
    await page.getByRole('textbox', { name: 'Value' }).fill(secretValue);
    await page.getByRole('button', { name: 'Next' }).click();
    await expect(page.getByRole('heading', { name: 'Review' })).toBeVisible();
  });

  await testStep(flow, 'Create the Secret', async () => {
    await page.getByRole('button', { name: 'Create' }).click();
    await expect(page).toHaveURL(/\/secrets\/[^/]+$/);
    await expect(page.getByRole('heading', { name: secretName, exact: true })).toBeVisible();
    const secretId = new URL(page.url()).pathname.split('/').filter(Boolean).pop();
    if (!secretId) {
      throw new Error('The Secret details URL did not contain a resource ID.');
    }
    process.stdout.write(`OSAC_SECRET_RESUME_ID=${secretId}\n`);
  });
});
