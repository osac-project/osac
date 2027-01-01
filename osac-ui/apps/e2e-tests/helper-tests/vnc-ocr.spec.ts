import { expect, test } from '@playwright/test';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { getActiveResourcesInfo } from 'node:process';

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
      element.textContent = 'Guest session ready\nconsolecheck';
    });
    await expect(ocr.read(await page.locator('pre').screenshot())).resolves.toContain(
      'Guest session ready',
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

test('releases the OCR worker when the local language model cannot initialize', async ({
  page,
}) => {
  const directory = await mkdtemp(path.join(tmpdir(), 'osac-ocr-model-'));
  const openMessagePorts = () =>
    getActiveResourcesInfo().filter((kind) => kind === 'MessagePort').length;
  try {
    await writeFile(path.join(directory, 'eng.traineddata.gz'), Buffer.from([0x1f, 0x8b, 0x08]));
    await page.setContent('<pre style="font: 16px monospace">consolecheck login:</pre>');
    const screenshot = await page.locator('pre').screenshot();
    const before = openMessagePorts();
    const ocr = createVncOcr({ modelDirectory: directory });
    try {
      await expect(ocr.read(screenshot)).rejects.toThrow('OCR could not read the VNC canvas.');
      await expect.poll(openMessagePorts).toBe(before);
    } finally {
      await ocr.close();
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
