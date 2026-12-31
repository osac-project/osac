import { type APIResponse, type Locator, type Page, type Response, expect } from '@playwright/test';
import { randomBytes } from 'node:crypto';
import { mkdir, readFile, rename, rm, rmdir, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

import {
  confirmRowDeletion,
  expectRowNotToExist,
  getTableRowByCellText,
} from './general/row_assertions';
import { logProgress } from './general/test_progress';
import {
  TenantsCreatePage,
  TenantsCredentialsPage,
  TenantsDeletePage,
  TenantsMainPage,
} from '../../locators/tenants';

const defaultTenantNames = ['shared', 'system'] as const;
const tenantApiPath = '/api/fulfillment/osac.private.v1.Tenants';

export interface TenantIdentity {
  id: string;
  creationTimestamp: string;
}

type TenantRecord = TenantIdentity;

export interface TenantCredentials {
  username: string;
  password: string;
}

const safeTenantName = (tenantName: string): string =>
  tenantName.replace(/[^a-zA-Z0-9._-]/g, '_') || 'tenant';

const tenantCredentialsDirectoryPath = (tenantName: string): string =>
  join(
    process.env.OSAC_E2E_CREDENTIALS_DIR || tmpdir(),
    `osac-${safeTenantName(tenantName)}-break-glass`,
  );

/** Return the retained VM SSH private-key path in the tenant credentials directory. */
export const tenantSshKeyFilePath = (tenantName: string): string =>
  join(tenantCredentialsDirectoryPath(tenantName), 'id_ed25519');

/** Return the temporary credential-file path for a tenant. */
export const tenantCredentialsFilePath = (tenantName: string): string =>
  join(
    tenantCredentialsDirectoryPath(tenantName),
    `${safeTenantName(tenantName)}-break-glass-credentials.txt`,
  );

const credentialFromFile = (contents: string, label: string): string => {
  const line = contents.split(/\r?\n/).find((entry) => entry.startsWith(`${label}:`));
  const value = line?.slice(label.length + 1).trim();
  if (!value) {
    throw new Error(`Tenant credentials file is missing ${label}.`);
  }
  return value;
};

// Filesystem errors can include credential file paths; testStep logs errors
// verbatim. Rethrow them without the path.
const readCredentialsFile = async (credentialsFile: string): Promise<string> => {
  try {
    return await readFile(credentialsFile, 'utf8');
  } catch {
    throw new Error('Could not read the tenant credentials file.');
  }
};

/** Read tenant credentials previously saved by createTenant. */
export const readTenantCredentials = async (
  credentialsFile: string,
): Promise<TenantCredentials> => {
  logProgress('tenant-credentials', 'Reading the generated tenant credentials.');
  const contents = await readCredentialsFile(credentialsFile);
  return {
    username: credentialFromFile(contents, 'Username'),
    password: credentialFromFile(contents, 'Password'),
  };
};

/** Use a configured password or generate an unpredictable replacement. */
export const tenantReplacementPassword = (password?: string): string =>
  password?.trim() || `Aa1!${randomBytes(24).toString('base64url')}`;

/** Stage the replacement before login, retaining it if submission or promotion fails. */
export const loginWithStagedTenantPassword = async (
  credentialsFile: string,
  password: string,
  login: () => Promise<boolean>,
): Promise<void> => {
  const contents = await readCredentialsFile(credentialsFile);
  if (!password.trim()) {
    throw new Error('Tenant replacement password is empty.');
  }
  if (/[\r\n\u2028\u2029]/.test(password)) {
    throw new Error('Tenant replacement password must be a single line.');
  }
  if (!/^Password: .*$/m.test(contents)) {
    throw new Error('Tenant credentials file is missing Password.');
  }
  const updatedContents = contents.replace(/^Password: .*$/m, () => `Password: ${password}`);
  const stagedFile = `${credentialsFile}.pending`;
  try {
    await writeFile(stagedFile, updatedContents, { encoding: 'utf8', flag: 'wx', mode: 0o600 });
  } catch {
    throw new Error('Could not stage the tenant replacement credentials.');
  }

  const passwordUpdated = await login();
  try {
    if (passwordUpdated) {
      await rename(stagedFile, credentialsFile);
    } else {
      await rm(stagedFile);
    }
  } catch {
    throw new Error('Could not finish updating the tenant credentials.');
  }
};

/** Remove the saved credentials for a tenant, if present. */
export const removeTenantCredentials = async (tenantName: string): Promise<void> => {
  logProgress('tenant-credentials', `Removing credentials for tenant "${tenantName}".`);
  await rm(tenantCredentialsFilePath(tenantName), { force: true });
  await rm(`${tenantCredentialsFilePath(tenantName)}.pending`, { force: true });
  await rm(tenantSshKeyFilePath(tenantName), { force: true });
  try {
    await rmdir(tenantCredentialsDirectoryPath(tenantName));
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code !== 'ENOENT' && code !== 'ENOTEMPTY') {
      throw error;
    }
  }
};

const escapeRegExp = (value: string): string => value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

const exactText = (value: string): RegExp =>
  new RegExp(`^\\s*${escapeRegExp(value.normalize('NFC'))}\\s*$`);

const getTenantRow = (page: Page, tenantName: string): Locator => {
  return getTableRowByCellText(
    page.getByRole(...TenantsMainPage.tenantsTable),
    TenantsMainPage.tenantRows,
    TenantsMainPage.tenantNameCell,
    exactText(tenantName),
  );
};

/** Select the table view so tenant rows are available to list-based helpers. */
export const selectTenantListView = async (page: Page): Promise<void> => {
  const listView = page.locator(...TenantsMainPage.listView);
  await expect(listView).toBeVisible();
  if ((await listView.getAttribute('aria-pressed')) !== 'true') {
    await listView.click();
  }
  await expect(listView).toHaveAttribute('aria-pressed', 'true');
};

const getTenantNames = async (page: Page): Promise<string[]> =>
  (
    await page
      .getByRole(...TenantsMainPage.tenantsTable)
      .locator(...TenantsMainPage.tenantRows)
      .locator(...TenantsMainPage.tenantNameCell)
      .allTextContents()
  )
    .map((tenantName) => tenantName.trim())
    .filter(Boolean);

/** Open the tenant creation page and verify its title. */
export const openCreateTenantPage = async (page: Page): Promise<void> => {
  const createTenant = page.getByRole(...TenantsMainPage.createTenant);
  await expect(createTenant).toBeVisible();
  await createTenant.click();

  await expect(page.getByRole(...TenantsCreatePage.createPageTitle)).toBeVisible();
};

/** Verify that a tenant row appears and return it for further checks. */
export const expectTenantToExist = async (
  page: Page,
  tenantName: string,
  timeout = 15_000,
): Promise<Locator> => {
  await selectTenantListView(page);
  const tenantRow = getTenantRow(page, tenantName);
  await expect(tenantRow).toHaveCount(1, { timeout });
  return tenantRow;
};

/** Verify that the requested tenant is not already present on the Tenants page. */
export const expectTenantNotToExist = async (page: Page, tenantName: string): Promise<void> => {
  await selectTenantListView(page);
  await expectRowNotToExist(
    getTenantRow(page, tenantName),
    `Cannot create tenant "${tenantName}": a tenant with this name already exists.`,
  );
};

/** Fill and submit the tenant creation form. */
const submitTenantForm = async (page: Page, tenantName: string, domainName = ''): Promise<void> => {
  // Enter the required tenant name.
  await page.getByLabel(...TenantsCreatePage.name).fill(tenantName);

  // The primary email domain is optional, so it is only filled when supplied.
  if (domainName) {
    await page.getByLabel(...TenantsCreatePage.primaryDomain).fill(domainName);
  }

  // Walk the General and Billing steps to the review step.
  await page.getByRole(...TenantsCreatePage.next).click();
  await expect(page.getByLabel(...TenantsCreatePage.externalBillingId)).toBeVisible();
  await page.getByRole(...TenantsCreatePage.next).click();

  // Submit the tenant creation wizard.
  await page.getByRole(...TenantsCreatePage.register).click();
};

const readTenantRecord = async (
  response: APIResponse | Response,
  tenantName: string,
): Promise<TenantRecord> => {
  if (!response.ok()) {
    throw new Error(`Tenant API request failed (HTTP ${response.status()}).`);
  }

  try {
    const { object } = (await response.json()) as {
      object?: {
        id?: string;
        metadata?: { creationTimestamp?: string };
      };
    };
    const creationTimestamp = object?.metadata?.creationTimestamp;
    if (
      object?.id === tenantName &&
      typeof creationTimestamp === 'string' &&
      Number.isFinite(Date.parse(creationTimestamp))
    ) {
      return {
        id: object.id,
        creationTimestamp,
      };
    }
  } catch {
    // An older deployment can return inline credentials. Keep the response out of errors.
  }
  throw new Error('The Tenant API did not return the expected tenant identity.');
};

/** Capture the identity acknowledged by the UI's successful Create request. */
export const submitTenantAndReadIdentity = async (
  page: Page,
  tenantName: string,
  domainName = '',
): Promise<TenantIdentity> => {
  const createUrl = new URL(`${tenantApiPath}/Create`, page.url()).href;
  const [response] = await Promise.all([
    page.waitForResponse(
      (result) => result.url() === createUrl && result.request().method() === 'POST',
    ),
    submitTenantForm(page, tenantName, domainName),
  ]);
  const { id, creationTimestamp } = await readTenantRecord(response, tenantName);
  return { id, creationTimestamp };
};

/** Read tenant identity through the authenticated OSAC browser session. */
export const getTenantFromBrowser = async (
  page: Page,
  tenantName: string,
): Promise<TenantRecord | undefined> => {
  const response = await page.request.post(new URL(`${tenantApiPath}/Get`, page.url()).href, {
    data: { id: tenantName },
    headers: { 'Connect-Protocol-Version': '1' },
  });
  try {
    return response.status() === 404 ? undefined : await readTenantRecord(response, tenantName);
  } finally {
    await response.dispose();
  }
};

/** Save credentials in a tenant-specific file for later Playwright projects. */
export const saveTenantCredentials = async (
  tenantName: string,
  { username, password }: TenantCredentials,
): Promise<void> => {
  const credentialsFile = tenantCredentialsFilePath(tenantName);
  const credentialsDirectory = tenantCredentialsDirectoryPath(tenantName);
  logProgress(
    'tenant-credentials',
    `Resetting the temporary credentials directory for tenant "${tenantName}".`,
  );
  await rm(credentialsDirectory, { force: true, recursive: true });
  await mkdir(credentialsDirectory, { mode: 0o700 });
  try {
    await writeFile(
      credentialsFile,
      [`Tenant: ${tenantName}`, `Username: ${username}`, `Password: ${password}`, ''].join('\n'),
      { encoding: 'utf8', flag: 'wx', mode: 0o600 },
    );
  } catch (error) {
    await rm(credentialsDirectory, { force: true, recursive: true });
    throw error;
  }
};

/** Create a tenant and save credentials from its details page. */
export const createTenant = async (
  page: Page,
  tenantName: string,
  onCreated: (tenant: TenantIdentity) => Promise<void>,
  domainName = '',
): Promise<void> => {
  const tenant = await submitTenantAndReadIdentity(page, tenantName, domainName);
  await onCreated(tenant);

  await page.goto('/admin/tenants');
  await expectTenantToBeSynced(page, tenantName, '', 120_000);
  const current = await getTenantFromBrowser(page, tenantName);
  if (!current || current.creationTimestamp !== tenant.creationTimestamp) {
    throw new Error('The tenant in the browser does not match the tenant created by this run.');
  }

  await page.goto(`/admin/tenants/${encodeURIComponent(tenantName)}`);
  const credentialsLink = page.getByRole(...TenantsCredentialsPage.credentialsLink);
  const revealValues = page.getByRole(...TenantsCredentialsPage.revealValues);
  await expect(credentialsLink).toBeVisible({ timeout: 720_000 });
  await credentialsLink.click();
  await revealValues.click();
  let username: string;
  let password: string;
  try {
    username = await page.getByRole(...TenantsCredentialsPage.username).inputValue();
    password = await page.getByRole(...TenantsCredentialsPage.password).inputValue();
  } finally {
    await page.getByRole(...TenantsCredentialsPage.hideValues).click();
  }
  // Avoid assertion errors that could include the displayed credentials.
  if (username !== `${tenantName}-osac-break-glass` || !password || password === '********') {
    throw new Error('The UI did not display usable tenant credentials.');
  }
  await saveTenantCredentials(tenantName, { username, password });

  await page.goto('/admin/tenants');
  await expect(page.getByRole(...TenantsMainPage.pageTitle)).toBeVisible();
};

/** Verify that a tenant is synchronized and, when supplied, has the expected domain. */
export const expectTenantToBeSynced = async (
  page: Page,
  tenantName: string,
  domainName = '',
  timeout = 15_000,
): Promise<void> => {
  const tenantRow = await expectTenantToExist(page, tenantName);
  await expect(tenantRow.locator(...TenantsMainPage.tenantStatusCell)).toHaveText('Synced', {
    timeout,
  });
  if (domainName) {
    await expect(tenantRow.locator(...TenantsMainPage.tenantPrimaryDomainCell)).toHaveText(
      exactText(domainName),
    );
  }
};

/** Verify that the default shared and system tenants are synced. */
export const expectDefaultTenants = async (page: Page): Promise<void> => {
  await selectTenantListView(page);
  for (const tenantName of defaultTenantNames) {
    const tenantRow = getTenantRow(page, tenantName);
    await expect(tenantRow).toHaveCount(1);
    await expect(tenantRow.locator(...TenantsMainPage.tenantStatusCell)).toHaveText('Synced');
  }
};

/** Delete a tenant and verify that its row disappears from the Tenants page. */
export const deleteTenant = async (page: Page, tenantName: string): Promise<void> => {
  // Locate the tenant row by its exact name.
  let tenantRow: Locator;
  try {
    tenantRow = await expectTenantToExist(page, tenantName, 3_000);
  } catch {
    const matchingRows = await getTenantRow(page, tenantName).count();
    const availableTenantNames = await getTenantNames(page);
    const availableTenants = availableTenantNames.length
      ? availableTenantNames.map((name) => `"${name}"`).join(', ')
      : 'none';

    if (matchingRows === 0) {
      throw new Error(
        `Cannot delete tenant "${tenantName}": no matching tenant was found. ` +
          `Available tenants: ${availableTenants}. Check tenant_name in ` +
          `apps/e2e-tests/extravars.yaml or create the tenant first.`,
      );
    }

    throw new Error(
      `Cannot delete tenant "${tenantName}": found ${matchingRows} matching rows; expected exactly one.`,
    );
  }

  // Open the tenant actions menu and select Delete.
  await tenantRow.locator(...TenantsMainPage.tenantActionsToggle).click();
  await page.getByRole(...TenantsDeletePage.deleteMenuItem).click();

  // Verify the delete dialog, tenant-specific title, warning text, and row removal.
  const deleteDialog = page.locator(...TenantsDeletePage.deleteDialog);
  await confirmRowDeletion(
    tenantRow,
    deleteDialog,
    deleteDialog.locator(...TenantsDeletePage.deleteTitle),
    deleteDialog.getByText(...TenantsDeletePage.deleteWarning),
    deleteDialog.getByRole(...TenantsDeletePage.deleteButton),
    tenantName,
    'Tenant',
    300_000,
    tenantRow.locator(...TenantsMainPage.tenantStatusCell),
  );

  await removeTenantCredentials(tenantName);
};
