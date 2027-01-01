import { type APIResponse, type Page, type Response, expect } from '@playwright/test';

import { resourceExistsById } from './general/connect';
import { withDeleteGuard } from './general/delete_guard';
import { selectOption } from './general/form_controls';
import { waitForSettledList } from './general/list_page';
import { clickAndAwaitResponse } from './general/submit';
import { logProgress } from './general/test_progress';
import { openMainPageOption } from './main.page';
import { type ResourceIdentity, parseResourceIdentity } from './resource_identity';
import {
  SecretCreateWizard,
  SecretDeleteDialog,
  SecretDetailsPage,
  SecretsPage,
} from '../../locators/secrets';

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

// ---- Windows user-data Secret journey (OSAC-9680) ----

export const SECRET_CREATE_REQUEST = /\/api\/fulfillment\/[\w.]*\.Secrets\/Create$/;
export const SECRET_DELETE_REQUEST = /\/api\/fulfillment\/[\w.]*\.Secrets\/Delete$/;
const SECRET_GET_PATH = '/api/fulfillment/osac.public.v1.Secrets/Get';

const WINDOWS_USER_DATA_LABEL = 'Windows user data';
const KEY_DELAY_MS = 50;

const secretTable = (page: Page) => page.getByRole(...SecretsPage.table);

const secretRow = (page: Page, name: string) =>
  secretTable(page)
    .getByRole('row')
    .filter({ has: page.getByRole('link', { name, exact: true }) });

/** A description-list group of the details page, found by its term. */
const detailsGroup = (page: Page, term: string) =>
  page
    .locator('.pf-v6-c-description-list__group')
    .filter({ has: page.locator('dt', { hasText: new RegExp(`^${term}$`) }) });

type SecretListState = 'empty' | 'error' | 'table';

/** Wait until the list settles on rows, an empty state, or an error. */
export const waitForSecretsList = (page: Page): Promise<SecretListState> =>
  waitForSettledList(page, {
    table: () => secretTable(page),
    loadError: () => page.getByRole(...SecretsPage.loadErrorTitle),
    emptyState: () => page.getByText(...SecretsPage.emptyStateTitle),
    filteredEmptyState: () => page.getByText(...SecretsPage.filteredEmptyStateTitle),
    message: 'The secret list did not finish loading.',
  });

/** Open the Secrets list from the primary navigation. */
export const openSecretsListPage = async (page: Page): Promise<void> => {
  await openMainPageOption(page, 'secrets');
  await expect(page.getByRole(...SecretsPage.pageTitle)).toBeVisible();
};

/** Search the list by name. The search box is debounced, so callers assert on rows afterwards. */
export const searchSecrets = async (page: Page, name: string): Promise<void> => {
  await page.getByRole(...SecretsPage.searchInput).fill(name);
};

/** Verify a named Secret is absent before creation (an error state is not "absent"). */
export const expectSecretNotListed = async (page: Page, name: string): Promise<void> => {
  await searchSecrets(page, name);
  // The search is debounced and keeps the previous data until it applies, and a
  // unique name matches nothing, so the applied filter settles on the filtered
  // empty state. That state is the signal the filter was applied; a loading
  // view or an error is never accepted, and a matching row must not be hidden
  // by a stale pre-filter table.
  await expect
    .poll(
      async () => {
        const state = await waitForSecretsList(page);
        if (state === 'error') {
          throw new Error('The secret list failed to load, so absence cannot be verified.');
        }
        return state === 'empty' && (await secretRow(page, name).count()) === 0;
      },
      { timeout: 10_000 },
    )
    .toBe(true);
};

/** Verify exactly one row shows the Secret, with its Type column. */
export const expectSecretListedWithType = async (
  page: Page,
  name: string,
  typeLabel: string,
): Promise<void> => {
  await searchSecrets(page, name);
  await waitForSecretsList(page);
  const row = secretRow(page, name);
  await expect(row).toHaveCount(1, { timeout: 30_000 });
  const typeCell = row.locator('td[data-label="Type"]');
  await expect(typeCell).toHaveText(typeLabel);
  // The table must show the label, never the raw enum or an unknown type.
  await expect(typeCell).not.toContainText('SECRET_TYPE_');
  await expect(typeCell).not.toContainText('Unspecified');
};

/** Open the Create secret wizard from the list. */
export const openCreateSecretWizard = async (page: Page): Promise<void> => {
  const create = page
    .getByRole(...SecretsPage.createButton)
    .or(page.getByRole('button', { name: 'Create secret', exact: true }));
  await create.click();
  await expect(page.getByRole(...SecretCreateWizard.pageTitle)).toBeVisible();
};

export interface CreateWindowsSecretParams {
  name: string;
  xml: string;
}

/**
 * Create a Windows user-data Secret by pasting the answer file, check the Review
 * step, and return the new id from the Create response. The id binds cleanup to
 * this run's resource, so it is returned before any navigation assertion; the
 * caller asserts the redirect to the details page after recording the id.
 */
export const createWindowsSecretByPaste = async (
  page: Page,
  params: CreateWindowsSecretParams,
): Promise<string> => {
  logProgress('secret-create', `Creating Windows user-data secret "${params.name}".`);

  // General step.
  await expect(page.getByRole('heading', { name: 'General', exact: true })).toBeVisible();
  await page.locator(...SecretCreateWizard.name).fill(params.name);
  await page.getByRole(...SecretCreateWizard.next).click();

  // Secret data step: the type list offers the new type with its description.
  await expect(page.getByRole('heading', { name: 'Secret data', exact: true })).toBeVisible();
  await page.locator(...SecretCreateWizard.secretType).click();
  const option = page.getByRole(...SecretCreateWizard.windowsUserDataOption);
  await expect(option).toBeVisible();
  await expect(option).toContainText('Unattend.xml answer file for Windows');
  await option.click();

  await expect(page.getByRole(...SecretCreateWizard.enterValueRadio)).toBeChecked();
  const valueField = page.getByRole(...SecretCreateWizard.windowsUserDataValue);
  await valueField.pressSequentially(params.xml, { delay: KEY_DELAY_MS });
  // Fail fast with a clear reason instead of waiting on a disabled Next button.
  await expect(valueField).toHaveValue(params.xml, { timeout: 15_000 });
  await expect(page.getByRole(...SecretCreateWizard.next)).toBeEnabled({ timeout: 15_000 });
  await page.getByRole(...SecretCreateWizard.next).click();

  // Review step: the data is reported as set and never echoed back.
  await expect(page.getByRole('heading', { name: 'Review', exact: true })).toBeVisible();
  const review = page.locator('dl[aria-label="Review"]');
  await expect(review).toContainText(params.name);
  await expect(review).toContainText(WINDOWS_USER_DATA_LABEL);
  await expect(review).toContainText('Set');
  await expect(page.locator('body')).not.toContainText('<unattend');

  const response = await clickAndAwaitResponse(
    page,
    () => page.getByRole(...SecretCreateWizard.create).click(),
    SECRET_CREATE_REQUEST,
    `Creating secret "${params.name}" produced no response within 60 seconds.`,
  );
  if (!response.ok()) {
    // Never include the request body: it carries the secret data.
    throw new Error(`Creating secret "${params.name}" failed with HTTP ${response.status()}.`);
  }
  const created = (await response.json()) as { object?: { id?: string } };
  const id = created.object?.id;
  if (!id) {
    throw new Error(`The create response for "${params.name}" carried no object id.`);
  }
  return id;
};

/** Details page: type label, key list and masked value, before any reveal. */
export const expectWindowsSecretDetails = async (page: Page, name: string): Promise<void> => {
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
  await expect(detailsGroup(page, 'Type')).toContainText(WINDOWS_USER_DATA_LABEL);
  await expect(detailsGroup(page, 'Key')).toContainText('userdata');
  await expect(page.getByRole('textbox')).toHaveValue('********');
};

/** Reveal the value, check it matches exactly, then hide it and check it is masked again. */
export const revealAndHideSecretValue = async (page: Page, expectedXml: string): Promise<void> => {
  await page.getByRole(...SecretDetailsPage.revealValues).click();
  await expect(page.getByRole(...SecretDetailsPage.revealedUserData)).toHaveValue(expectedXml);
  await page.getByRole(...SecretDetailsPage.hideValues).click();
  await expect(page.getByRole('textbox')).toHaveValue('********');
  await expect(page.locator('body')).not.toContainText('<unattend');
};

/** Click the Secrets breadcrumb on a details page. */
export const backToSecretsList = async (page: Page): Promise<void> => {
  await page
    .getByRole('navigation', { name: 'Breadcrumb' })
    .getByRole('link', { name: 'Secrets', exact: true })
    .click();
  await expect(page.getByRole(...SecretsPage.pageTitle)).toBeVisible();
};

/** Open a Secret's details page from its list row. */
export const openSecretFromList = async (page: Page, name: string): Promise<void> => {
  await secretRow(page, name).getByRole('link', { name, exact: true }).click();
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
};

export const secretExistsById = (page: Page, id: string): Promise<boolean> =>
  resourceExistsById(page, SECRET_GET_PATH, id);

/**
 * Delete from the details page, bound to the recorded id: a delete request that
 * targets a different id is blocked and reported.
 */
export const deleteSecretFromDetails = async (
  page: Page,
  name: string,
  expectedId: string,
): Promise<void> => {
  const blocked = await withDeleteGuard(page, SECRET_DELETE_REQUEST, expectedId, async () => {
    logProgress('secret-delete', `Deleting secret "${name}".`);
    await page.getByRole(...SecretDetailsPage.delete).click();
    const dialog = page.locator(...SecretDeleteDialog.dialog);
    await expect(dialog).toBeVisible();
    // The heading's accessible name carries a "Warning alert:" status prefix.
    await expect(dialog.getByRole('heading', { name: `Delete ${name}?` })).toBeVisible();
    await expect(dialog.getByText(...SecretDeleteDialog.warning)).toBeVisible();
    await dialog.getByRole(...SecretDeleteDialog.confirmDelete).click();
    await expect(page).toHaveURL(/\/secrets$/);
  });
  if (blocked) {
    throw new Error(blocked);
  }
  await expect
    .poll(() => secretExistsById(page, expectedId), {
      timeout: 60_000,
      intervals: [500, 1_000, 2_000],
      message: `Secret "${name}" still exists after the delete request.`,
    })
    .toBe(false);
};

/**
 * Delete only the Secret this run recorded, by id. Without a record nothing is
 * touched: a Secret that happens to use the same name may belong to someone else.
 */
export const deleteSecretIfPresent = async (
  page: Page,
  name: string,
  expectedId: string | undefined,
): Promise<boolean> => {
  if (!expectedId) {
    logProgress('secret-delete', `No recorded id for "${name}"; leaving any same-named secret.`);
    return false;
  }
  if (!(await secretExistsById(page, expectedId))) {
    logProgress('secret-delete', `Secret "${name}" is already absent.`);
    return false;
  }
  await page.goto(`/secrets/${expectedId}`);
  await expect(page.getByRole('heading', { name, exact: true })).toBeVisible();
  await deleteSecretFromDetails(page, name, expectedId);
  logProgress('secret-delete', `Secret "${name}" was deleted.`);
  return true;
};
