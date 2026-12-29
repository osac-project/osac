import { type Page, expect } from '@playwright/test';

import { resourceExistsById } from './general/connect';
import { withDeleteGuard } from './general/delete_guard';
import { waitForSettledList } from './general/list_page';
import { clickAndAwaitResponse } from './general/submit';
import { logProgress } from './general/test_progress';
import { openMainPageOption } from './main.page';
import {
  SecretCreateWizard,
  SecretDeleteDialog,
  SecretDetailsPage,
  SecretsPage,
} from '../../locators/secrets';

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
