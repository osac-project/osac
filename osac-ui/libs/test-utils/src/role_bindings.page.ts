import { type Page, expect } from '@playwright/test';

import { selectOption } from './general/form_controls';
/** Grant the tenant-admin role through the provider-admin Role Bindings page. */
export const createTenantAdminRoleBinding = async (
  page: Page,
  tenantName: string,
  username: string,
): Promise<void> => {
  const bindingName = `${tenantName}-tenant-admin`;
  // The provider-admin navigation does not currently link to this page.
  await page.goto('/tenant/role-binding');
  await expect(page.getByRole('heading', { name: 'Role Bindings', exact: true })).toBeVisible();
  await page.getByRole('link', { name: 'Create role binding', exact: true }).click();
  await expect(
    page.getByRole('heading', { name: 'Create role binding', exact: true }),
  ).toBeVisible();
  await selectOption(page, ['[id="metadata.tenant"]'], tenantName, 0, true);
  await page.getByLabel('Name', { exact: true }).fill(bindingName);
  await selectOption(page, ['#users'], username, 0, true);
  await selectOption(page, ['#role'], 'Tenant administrator', 0, true);
  await page.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(page).toHaveURL((url) => url.pathname === '/tenant/role-binding');
  const binding = page.locator('tr, .pf-v6-c-card').filter({
    has: page.getByText(bindingName, { exact: true }),
  });
  const ready = binding.getByText('Ready', { exact: true });
  const failed = binding.getByText('Failed', { exact: true });
  await expect(ready.or(failed).first()).toBeVisible({ timeout: 120_000 });
  if (await failed.isVisible()) {
    throw new Error(`Role binding "${bindingName}" failed to become ready.`);
  }
};
