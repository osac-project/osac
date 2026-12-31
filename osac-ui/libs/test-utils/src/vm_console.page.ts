/** Browser interactions and guest output checks for the VM console. */
import { type Page, expect } from '@playwright/test';
import { stripVTControlCharacters } from 'node:util';

import { pasteConsolePassword } from './general/paste_console_password';
import { createVncOcr } from './vnc_ocr';
import { VmConsolePage, VmDetailsActionButtons } from '../../locators/vms';

export const openConsole = async (page: Page, transport: 'serial' | 'vnc') => {
  const [viewer] = await Promise.all([
    page.context().waitForEvent('page'),
    page.getByRole(...VmDetailsActionButtons.openConsole).click(),
  ]);
  const ocr = transport === 'vnc' ? createVncOcr() : undefined;
  let output = '';
  viewer.on('websocket', (socket) => {
    if (new URL(socket.url()).pathname.endsWith('/console_sessions/connect')) {
      socket.on('framereceived', ({ payload }) => {
        output = (output + payload.toString()).slice(-16_384);
      });
    }
  });
  try {
    await viewer.waitForURL('**/vms/*/console');
    const selectType = viewer.getByRole(...VmConsolePage.selectType);
    const [role, options] = VmConsolePage[transport];
    if ((await selectType.innerText()).trim() !== options.name) {
      await selectType.click();
      await viewer.getByRole(role, options).click();
    }
    await expect(selectType).toHaveText(options.name);
    const pasteButton = viewer.getByRole(...VmConsolePage.paste);
    await expect(pasteButton).toBeEnabled({ timeout: 45_000 });
    const canvas = viewer
      .getByTestId(...VmConsolePage.vncViewerId)
      .locator(...VmConsolePage.canvas);
    if (transport === 'vnc') {
      await canvas.click();
    }

    return {
      close: async () => {
        try {
          await ocr?.close();
        } finally {
          await viewer.close();
        }
      },
      press: (key: string) => viewer.keyboard.press(key),
      typeLine: async (text: string) => {
        await viewer.keyboard.type(text);
        await viewer.keyboard.press('Enter');
      },
      submitPassword: async (password: string, waitForGuest: () => Promise<void>) => {
        try {
          await pasteConsolePassword(viewer, pasteButton, password, waitForGuest);
        } finally {
          // Clicking the toolbar moves focus away from the guest keyboard.
          if (transport === 'vnc') {
            await canvas.click();
          } else {
            await viewer
              .getByTestId(...VmConsolePage.serialViewerId)
              .locator(...VmConsolePage.terminalInput)
              .focus();
          }
        }
      },
      read: async () => (ocr ? ocr.read(await canvas.screenshot()) : output),
      resetOutput: () => {
        output = '';
      },
    };
  } catch (error) {
    await viewer.close();
    throw error;
  }
};

export const waitForConsole = async (
  console: Awaited<ReturnType<typeof openConsole>>,
  predicate: (lines: string[]) => boolean,
  message: string,
  options: { timeout?: number; onPending?: () => Promise<void> } = {},
) =>
  expect
    .poll(
      async () => {
        const screen = await console.read();
        const lines = stripVTControlCharacters(screen)
          .split(/\r?\n/)
          .map((line) => line.trim())
          .filter(Boolean);
        const matched = predicate(lines);
        if (!matched) {
          await options.onPending?.();
        }
        return matched;
      },
      { message, timeout: options.timeout ?? 25_000, intervals: [1_000, 2_000, 3_000] },
    )
    .toBe(true);
