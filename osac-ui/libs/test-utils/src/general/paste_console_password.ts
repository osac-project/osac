import type { Locator, Page } from '@playwright/test';

export const pasteConsolePassword = async (
  page: Page,
  pasteButton: Locator,
  password: string,
  waitForGuest: () => Promise<void>,
): Promise<void> => {
  if (!/^[a-f0-9]+$/.test(password)) {
    throw new Error('The console fixture requires a lowercase hexadecimal password.');
  }

  const origin = new URL(page.url()).origin;
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'], { origin });
  try {
    // Evaluate keeps its argument out of reporter action titles. Include Enter
    // in the paste so the VNC viewer sends it after the password keystrokes.
    await page.evaluate((value) => navigator.clipboard.writeText(value + '\n'), password);
    await pasteButton.click();
    await waitForGuest();
  } finally {
    await page.evaluate(() => navigator.clipboard.writeText('')).catch(() => {});
  }
};
