import { expect, test } from '@playwright/test';

import { selectOption } from '../../../libs/test-utils/src/general/form_controls';
import {
  instanceTypeOptionName,
  resizeVmInstanceType,
} from '../../../libs/test-utils/src/vms.page';

const target = { name: 'type.1', vcpus: 4, memoryGib: 8 };
const options = `
  <div role="option" onclick="localStorage.setItem('selected', 'other')">typeX1 <span>4 vCPUs · 8 GiB</span></div>
  <div role="option" onclick="localStorage.setItem('selected', 'target')">type.1 <span>4 vCPUs · 8 GiB</span></div>
  <div role="option" onclick="localStorage.setItem('selected', 'wrong-size')">type.1-extra <span>4 vCPUs · 8 GiB</span></div>`;

test('selects the exact launch instance type and sizing', async ({ page }) => {
  await page.route('**/launch', (route) => route.fulfill({ contentType: 'text/html', body: '' }));
  await page.goto('/launch');
  await page.setContent(
    `<button id="type">Instance type</button><div role="listbox">${options}</div>`,
  );
  await selectOption(page, ['#type'], instanceTypeOptionName(target));
  expect(await page.evaluate(() => localStorage.getItem('selected'))).toBe('target');
  expect(
    await page
      .getByRole('option', { name: instanceTypeOptionName({ ...target, vcpus: 6 }) })
      .count(),
  ).toBe(0);
});

test('selects the exact resize target in the modal menu', async ({ page }) => {
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({
      contentType: 'text/html; charset=utf-8',
      body: `<button onclick="document.getElementById('edit').hidden = false">Edit instance type</button>
        <div id="edit" role="dialog" aria-label="Edit instance type" hidden>
          <input role="combobox" onclick="document.getElementById('options').hidden = false">
          <button onclick="document.getElementById('edit').remove()">Save</button>
        </div><div id="options" role="listbox" hidden>${options}</div>`,
    }),
  );
  await page.goto('/vms/vm-1');
  await resizeVmInstanceType(page, target);
  expect(await page.evaluate(() => localStorage.getItem('selected'))).toBe('target');
});
