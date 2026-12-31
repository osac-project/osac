import { expect, test } from '@playwright/test';

import { createVncOcr } from '../../../libs/test-utils/src/vnc_ocr';

test.use({ deviceScaleFactor: 2 });

test('reads guest output from a screenshot using the bundled OCR model', async ({ page }) => {
  await page.setContent(
    '<pre style="font: 16px monospace">Fedora Linux\nconsolecheck login:</pre>',
  );
  const ocr = createVncOcr();
  try {
    const screen = await page.locator('pre').screenshot();
    await expect(ocr.read(screen)).resolves.toContain('consolecheck login:');
    await page.locator('pre').evaluate((element) => {
      element.textContent = 'whoami\nconsolecheck';
    });
    await expect(ocr.read(await page.locator('pre').screenshot())).resolves.toContain(
      'consolecheck',
    );
  } finally {
    await ocr.close();
  }
});

test('can read a new screenshot after rejecting an unreadable screenshot', async ({ page }) => {
  const ocr = createVncOcr();
  try {
    await expect(ocr.read(Buffer.from('synthetic invalid image'))).rejects.toThrow(
      'OCR could not read the VNC canvas.',
    );
    await page.setContent('<pre style="font: 16px monospace">consolecheck login:</pre>');
    await expect(ocr.read(await page.locator('pre').screenshot())).resolves.toContain(
      'consolecheck login:',
    );
  } finally {
    await ocr.close();
  }
});
