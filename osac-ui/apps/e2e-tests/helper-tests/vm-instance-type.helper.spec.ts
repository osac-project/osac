import { type Page, expect, test } from '@playwright/test';

import { selectOption } from '../../../libs/test-utils/src/general/form_controls';
import {
  expectGpuResizeOptions,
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

const gpu = { count: 1, resourceName: 'nvidia.com/A100' };
const compatibleTypes = [
  { name: 'gpu-small', vcpus: 2, memoryGib: 4, gpu },
  { name: 'gpu-medium', vcpus: 4, memoryGib: 8, gpu },
];

// The selector list request is what proves the menu filtering is not merely a
// missing list entry, so the fixture must serve it like the deployed UI does.
const selectorListItems = [
  ...compatibleTypes.map(({ name }) => ({ metadata: { name } })),
  { metadata: { name: 'gpu-incompatible' } },
];
const selectorListPath = '/api/fulfillment/osac.public.v1.InstanceTypes/List';

const setupGpuResizeDialog = async (
  page: Page,
  escapeClosesDialog: boolean,
  smallSizing = '2 vCPUs · 4 GiB · 1 GPU (nvidia.com/A100)',
): Promise<void> => {
  const dialogHtml = `
    <dl><div><dt>Instance type</dt><dd><button id="edit-button" aria-label="Edit instance type"></button></dd></div></dl>
    <div id="edit" role="dialog" aria-label="Edit instance type" hidden>
      <p>GPU configuration cannot change during resize</p>
      <input role="combobox">
      <button id="cancel">Cancel</button>
      <button id="save">Save</button>
    </div>
    <div id="options" role="listbox" hidden>
      <div role="option"><span>gpu-small</span><span>${smallSizing}</span></div>
      <div role="option"><span>gpu-medium</span><span>4 vCPUs · 8 GiB · 1 GPU (nvidia.com/A100)</span></div>
    </div>
  `;
  await page.route('**/osac.public.v1.InstanceTypes/List', (route) =>
    route.fulfill({
      contentType: 'application/json',
      body: JSON.stringify({ items: selectorListItems }),
    }),
  );
  await page.route('**/vms/vm-1', (route) =>
    route.fulfill({ contentType: 'text/html; charset=utf-8', body: dialogHtml }),
  );
  await page.goto('/vms/vm-1');
  await page.evaluate(
    ({ closeDialog, listPath }) => {
      const dialog = document.querySelector<HTMLElement>('#edit');
      const menu = document.querySelector<HTMLElement>('#options');
      if (!dialog || !menu) {
        throw new Error('GPU resize fixture is missing its dialog or menu.');
      }
      document.querySelector('#edit-button')?.addEventListener('click', () => {
        dialog.hidden = false;
        // The deployed selector loads its options when the dialog opens, and the
        // helper waits for that response to prove the filtering is not merely a
        // missing list entry.
        void fetch(listPath, {
          method: 'POST',
          headers: { 'Connect-Protocol-Version': '1' },
        });
      });
      document.querySelector('[role="combobox"]')?.addEventListener('click', () => {
        menu.hidden = false;
      });
      document.querySelector('[role="combobox"]')?.addEventListener('keydown', (event) => {
        if ((event as KeyboardEvent).key === 'Escape') {
          menu.hidden = true;
          if (closeDialog) {
            dialog.remove();
          }
        }
      });
      document.querySelector('#cancel')?.addEventListener('click', () => dialog.remove());
      document.querySelector('#save')?.addEventListener('click', () => {
        document.body.dataset.saved = 'true';
      });
    },
    { closeDialog: escapeClosesDialog, listPath: selectorListPath },
  );
};

for (const escapeClosesDialog of [false, true]) {
  test(`checks GPU options without saving (Escape closes dialog: ${escapeClosesDialog})`, async ({
    page,
  }) => {
    await setupGpuResizeDialog(page, escapeClosesDialog);
    await expectGpuResizeOptions(page, compatibleTypes, ['gpu-incompatible']);
    await expect(page.locator('body')).not.toHaveAttribute('data-saved');
  });
}

test('rejects GPU option sizing that only contains the expected numbers', async ({ page }) => {
  await setupGpuResizeDialog(page, false, '12 vCPUs · 64 GiB · 11 GPU (nvidia.com/A100)');
  await expect(
    expectGpuResizeOptions(page, compatibleTypes, ['gpu-incompatible']),
  ).rejects.toThrow();
});

test('accepts plural GPU sizing', async ({ page }) => {
  await setupGpuResizeDialog(page, false, '2 vCPUs · 4 GiB · 2 GPUs (nvidia.com/A100)');
  await expectGpuResizeOptions(
    page,
    [{ ...compatibleTypes[0], gpu: { ...gpu, count: 2 } }, compatibleTypes[1]],
    [],
  );
});
