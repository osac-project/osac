import { expect, test } from '@playwright/test';

import {
  expectCatalogItemNotListed,
  openCreateCatalogItemPage,
} from '../../../libs/test-utils/src/catalog.page';

test('selects the VM tab when another catalog type is selected', async ({ page }) => {
  await page.setContent(`
    <div role="tablist">
      <button role="tab" aria-selected="false"
        onclick="this.setAttribute('aria-selected', 'true')">Virtual Machines <span>12</span></button>
    </div>
  `);

  await expectCatalogItemNotListed(page, 'missing');
  await expect(page.getByRole('tab', { name: 'Virtual Machines 12' })).toHaveAttribute(
    'aria-selected',
    'true',
  );
});

test('opens the VM catalog wizard through the create menu', async ({ page }) => {
  await page.route('**/catalog', (route) => route.fulfill({ contentType: 'text/html', body: '' }));
  await page.route('**/catalog/vm/create', (route) =>
    route.fulfill({ contentType: 'text/html', body: '<h1>Create VM Catalog Item</h1>' }),
  );
  await page.goto('/catalog');
  await page.setContent(`
    <div role="tablist"><button role="tab" aria-selected="true"
      onclick="localStorage.setItem('selected-tab-clicked', 'yes')">Virtual Machines 0</button></div>
    <button onclick="document.getElementById('create-menu').hidden = false">Create catalog item</button>
    <div id="create-menu" role="menu" hidden>
      <a role="menuitem" href="/catalog/vm/create">Create VM catalog item</a>
    </div>
  `);

  await openCreateCatalogItemPage(page);
  await expect(page).toHaveURL(/\/catalog\/vm\/create$/);
  expect(await page.evaluate(() => localStorage.getItem('selected-tab-clicked'))).toBeNull();
});
