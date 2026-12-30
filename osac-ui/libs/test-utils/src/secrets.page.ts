import { type APIResponse, type Page, type Response, expect } from '@playwright/test';

import { selectOption } from './general/form_controls';
import { openMainPageOption } from './main.page';
import { type ResourceIdentity, parseResourceIdentity } from './resource_identity';
import { SecretsPage } from '../../locators/secrets';

export interface SshKeyIdentity extends ResourceIdentity {
  projectName: string;
}

const secretsApi = '/api/fulfillment/osac.public.v1.Secrets';

class RetryableSshKeyLookupError extends Error {}

const readSshKeyIdentity = async (
  response: APIResponse | Response,
  projectName: string,
): Promise<SshKeyIdentity> => {
  if (!response.ok()) {
    throw new Error(`SSH-key lookup failed (HTTP ${response.status()}).`);
  }
  const { object } = (await response.json()) as {
    object?: { type?: string };
  };
  const invalidIdentityMessage = 'The Secrets API did not return an SSH-key identity.';
  if (object?.type !== 'SECRET_TYPE_SSH_PUBLIC_KEY') {
    throw new Error(invalidIdentityMessage);
  }
  // Never retain the Secret's data in run state or diagnostics.
  return {
    ...parseResourceIdentity(object, invalidIdentityMessage),
    projectName,
  };
};

export const getOwnedSshKey = async (
  page: Page,
  owned: SshKeyIdentity,
): Promise<SshKeyIdentity | undefined> => {
  const response = await page.request
    .post(new URL(`${secretsApi}/Get`, page.url()).href, {
      data: { id: owned.id },
      headers: { 'Connect-Protocol-Version': '1' },
    })
    .catch((error: unknown) => {
      throw new RetryableSshKeyLookupError('SSH-key lookup failed due to a network error.', {
        cause: error,
      });
    });
  try {
    if (response.status() >= 500 && response.status() < 600) {
      throw new RetryableSshKeyLookupError(`SSH-key lookup failed (HTTP ${response.status()}).`);
    }
    if (response.status() === 404) {
      const body = (await response.json()) as { code?: string };
      if (body.code === 'not_found') {
        return undefined;
      }
    }
    const current = await readSshKeyIdentity(response, owned.projectName);
    if (
      current.id !== owned.id ||
      current.name !== owned.name ||
      current.tenant !== owned.tenant ||
      current.project !== owned.project ||
      current.creationTimestamp !== owned.creationTimestamp
    ) {
      throw new Error('The SSH key does not match the Secret created by this run.');
    }
    return current;
  } finally {
    await response.dispose();
  }
};

/** Register a generated public key through the same wizard used by a tenant admin. */
export const createSshKey = async (
  page: Page,
  tenant: string,
  name: string,
  publicKey: string,
  onCreated: (key: SshKeyIdentity) => Promise<void>,
): Promise<void> => {
  await openMainPageOption(page, 'secrets');
  await expect(page.getByRole(...SecretsPage.title)).toBeVisible();
  await page.getByRole(...SecretsPage.create).click();
  const projectName = await selectOption(page, SecretsPage.project, 'Root', 0, true);
  await page.getByLabel(...SecretsPage.name).fill(name);
  await page.getByRole(...SecretsPage.next).click();
  await selectOption(page, SecretsPage.secretType, /^SSH public key/);
  // OSAC-9073: file upload rejects a valid public key with a trailing newline.
  // Use Enter value, not a CLI/API create; newline-terminated upload remains uncovered.
  await page.getByRole(...SecretsPage.enterValue).check();
  await page.getByLabel(...SecretsPage.publicKey).fill(publicKey);
  await page.getByRole(...SecretsPage.next).click();
  const review = page.getByLabel(...SecretsPage.review);
  await expect(review.getByText(name, { exact: true })).toBeVisible();
  await expect(review.getByText(...SecretsPage.sshType)).toBeVisible();
  const [response] = await Promise.all([
    page.waitForResponse(
      (result) =>
        new URL(result.url()).pathname === `${secretsApi}/Create` &&
        result.request().method() === 'POST',
    ),
    page.getByRole(...SecretsPage.submit).click(),
  ]);
  const key = await readSshKeyIdentity(response, projectName);
  if (key.name !== name || key.tenant !== tenant) {
    throw new Error('The created SSH key belongs to an unexpected name or tenant.');
  }
  await onCreated(key);
  // The VM wizard sends a name-only key reference, which resolves in Root (OSAC-6931).
  if (key.project !== '') {
    throw new Error('The SSH key must belong to the default project.');
  }
  await expect(page).toHaveURL((url) => url.pathname === `/secrets/${key.id}`);
  await page.reload();
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
  if (!(await getOwnedSshKey(page, key))) {
    throw new Error('The created SSH key was not persisted.');
  }
};

/** Fail closed before deleting the key or its tenant if any VM still exists. */
export const expectTenantVmsDeleted = async (page: Page, tenant: string): Promise<void> => {
  const response = await page.request.post(
    new URL('/api/fulfillment/osac.public.v1.ComputeInstances/List', page.url()).href,
    {
      data: { filter: `this.metadata.tenant == ${JSON.stringify(tenant)}`, limit: 1 },
      headers: { 'Connect-Protocol-Version': '1' },
    },
  );
  try {
    if (!response.ok()) {
      throw new Error(`VM cleanup verification failed (HTTP ${response.status()}).`);
    }
    const body = (await response.json()) as { items?: unknown[]; total?: number; size?: number };
    // Protobuf JSON omits an empty repeated field. An empty reply is valid only
    // after a successful typed RPC, never after a UI loading/error state.
    if (
      !body ||
      typeof body !== 'object' ||
      Array.isArray(body) ||
      (body.items !== undefined && !Array.isArray(body.items)) ||
      (body.total !== undefined && (!Number.isInteger(body.total) || body.total < 0)) ||
      (body.size !== undefined && (!Number.isInteger(body.size) || body.size < 0))
    ) {
      throw new Error('VM cleanup returned an incomplete or invalid list.');
    }
    if (body.items?.length || body.total || body.size) {
      throw new Error('VM cleanup is incomplete; retaining the SSH key and tenant.');
    }
  } finally {
    await response.dispose();
  }
};

/** UI deletion by recorded ID, never by a potentially reused name. */
export const deleteSshKey = async (
  page: Page,
  owned: SshKeyIdentity,
  timeout = 60_000,
): Promise<void> => {
  await expectTenantVmsDeleted(page, owned.tenant);
  if (!(await getOwnedSshKey(page, owned))) {
    return;
  }
  await page.goto(`/secrets/${encodeURIComponent(owned.id)}`);
  await expect(page.getByRole('heading', { name: owned.name, exact: true })).toBeVisible();
  await page.getByRole(...SecretsPage.delete).click();
  const dialog = page.getByRole('dialog', {
    name: `Warning alert: Delete ${owned.name}?`,
    exact: true,
  });
  await expect(dialog).toBeVisible();
  // Recheck immediately before the destructive UI action.
  if (!(await getOwnedSshKey(page, owned))) {
    throw new Error('The SSH key disappeared before UI deletion; retry cleanup.');
  }
  await expectTenantVmsDeleted(page, owned.tenant);
  const [response] = await Promise.all([
    page.waitForResponse(
      (result) =>
        new URL(result.url()).pathname === `${secretsApi}/Delete` &&
        result.request().method() === 'POST',
    ),
    dialog.getByRole(...SecretsPage.delete).click(),
  ]);
  if (!response.ok()) {
    throw new Error(`SSH-key deletion failed (HTTP ${response.status()}).`);
  }
  await expect(page).toHaveURL((url) => url.pathname === '/secrets');
  await expect
    .poll(
      async () => {
        try {
          return await getOwnedSshKey(page, owned);
        } catch (error) {
          if (error instanceof RetryableSshKeyLookupError) {
            return error.message;
          }
          throw error;
        }
      },
      {
        message: 'Wait for the run-owned SSH key to be deleted',
        timeout,
        intervals: [500, 1_000, 2_000],
      },
    )
    .toBeUndefined();
  await page.reload();
  await expect(page.getByRole(...SecretsPage.title)).toBeVisible();
  await expect(page.getByRole('link', { name: owned.name, exact: true })).toHaveCount(0);
};
