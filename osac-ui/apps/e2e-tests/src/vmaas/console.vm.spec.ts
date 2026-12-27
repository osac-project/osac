import { type Locator, type Page, expect, test } from '@playwright/test';
import { spawn } from 'node:child_process';
import { readFile } from 'node:fs/promises';
import { stripVTControlCharacters } from 'node:util';

import { VmConsolePage, VmDetailsActionButtons } from '../../../../libs/locators/vms';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import {
  openVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';

const vmName = process.env.OSAC_CONSOLE_VM_NAME;
const guestUser = process.env.OSAC_CONSOLE_GUEST_USERNAME;
const guestPasswordFile = process.env.OSAC_CONSOLE_GUEST_PASSWORD_FILE;
const tenantUser = process.env.OSAC_CONSOLE_TENANT_USERNAME;
const tenantPassword = process.env.OSAC_CONSOLE_TENANT_PASSWORD;

const readScreen = async (canvas: Locator): Promise<string> => {
  const png = await canvas.screenshot();
  return new Promise((resolve, reject) => {
    const ocr = spawn('tesseract', ['stdin', 'stdout', '--psm', '11'], {
      stdio: ['pipe', 'pipe', 'ignore'],
    });
    let output = '';
    const timeout = setTimeout(() => ocr.kill(), 5_000);
    ocr.stdout.setEncoding('utf8');
    ocr.stdout.on('data', (chunk: string) => {
      output += chunk;
    });
    ocr.stdin.on('error', () => {});
    ocr.on('error', () =>
      reject(new Error('Install Tesseract with English language data for VNC checks.')),
    );
    ocr.on('close', (code) => {
      clearTimeout(timeout);
      if (code === 0) {
        resolve(output);
      } else {
        reject(new Error('Tesseract could not read the VNC canvas.'));
      }
    });
    ocr.stdin.end(png);
  });
};

const openConsole = async (page: Page, transport: 'serial' | 'vnc') => {
  const [viewer] = await Promise.all([
    page.context().waitForEvent('page'),
    page.getByRole(...VmDetailsActionButtons.openConsole).click(),
  ]);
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
    await expect(viewer.getByRole(...VmConsolePage.paste)).toBeEnabled({ timeout: 45_000 });
    const canvas = viewer.getByTestId('vnc-console-viewer').locator('canvas');
    if (transport === 'vnc') {
      await canvas.click();
    }

    return {
      close: () => viewer.close(),
      press: (key: string) => viewer.keyboard.press(key),
      typeLine: async (text: string) => {
        await viewer.keyboard.type(text);
        await viewer.keyboard.press('Enter');
      },
      read: () => (transport === 'vnc' ? readScreen(canvas) : Promise.resolve(output)),
      resetOutput: () => {
        output = '';
      },
    };
  } catch (error) {
    await viewer.close();
    throw error;
  }
};

const waitForConsole = async (
  console: Awaited<ReturnType<typeof openConsole>>,
  predicate: (lines: string[]) => boolean,
  message: string,
) =>
  expect
    .poll(
      async () => {
        const screen = await console.read();
        const lines = stripVTControlCharacters(screen)
          .split(/\r?\n/)
          .map((line) => line.trim())
          .filter(Boolean);
        return predicate(lines);
      },
      { message, timeout: 25_000 },
    )
    .toBe(true);

test.describe.configure({ mode: 'serial' });

for (const transport of ['serial', 'vnc'] as const) {
  test(`OSAC-8906 logs in through browser ${transport} and verifies access after reconnect`, async ({
    page,
  }) => {
    test.skip(!vmName, 'Set OSAC_CONSOLE_VM_NAME to run against a dedicated Fedora guest.');
    if (!vmName || !guestUser || !guestPasswordFile || !tenantUser || !tenantPassword) {
      throw new Error(
        'Configure the OSAC_CONSOLE tenant and guest credentials before running this project.',
      );
    }
    test.setTimeout(240_000);
    const password = (await readFile(guestPasswordFile, 'utf8')).replace(/\r?\n$/, '');
    if (!password) {
      throw new Error('The guest password file is empty.');
    }

    await openAndLogin(page, '/', tenantUser, tenantPassword, 'tenant_admin');
    await openVmsPage(page);
    await openVmDetailsPage(page, vmName);
    await waitForVmToBeRunning(page, vmName);

    const atLogin = (lines: string[]) => /\blogin\s*[:;._|]*$/i.test(lines.at(-1) ?? '');
    const atShell = (lines: string[]) => (lines.at(-1) ?? '').includes(`${guestUser}@`);
    const verifyIdentity = async (console: Awaited<ReturnType<typeof openConsole>>) => {
      console.resetOutput();
      if (transport === 'serial') {
        await console.typeLine('printf "OSAC_GUEST_%s\\n" "$(id -un)"');
        await waitForConsole(
          console,
          (lines) => lines.some((line) => line.includes(`OSAC_GUEST_${guestUser}`)),
          'Verify the guest user over serial',
        );
      } else {
        await console.press('Control+l');
        await waitForConsole(console, atShell, 'Wait for the authenticated VNC shell');
        await console.typeLine('whoami');
        await waitForConsole(
          console,
          (lines) => lines.slice(-4).includes(guestUser),
          'Verify the guest user on the VNC display',
        );
      }
    };

    await test.step('Log in and verify the guest user', async () => {
      const console = await openConsole(page, transport);
      try {
        if (transport === 'serial') {
          await console.press('Enter');
        }
        await waitForConsole(
          console,
          (lines) => atLogin(lines) || atShell(lines),
          'Wait for the guest console',
        );
        const screen = await console.read();
        const lastLine = stripVTControlCharacters(screen).trimEnd().split(/\r?\n/).at(-1) ?? '';
        if (lastLine.includes(`${guestUser}@`)) {
          console.resetOutput();
          await console.typeLine('exit');
          await waitForConsole(console, atLogin, 'Log out of the previous guest session');
        }
        console.resetOutput();
        await console.typeLine(guestUser);
        await waitForConsole(
          console,
          (lines) => /password:$/i.test(lines.at(-1) ?? ''),
          'Wait for the guest password prompt',
        );
        console.resetOutput();
        await console.typeLine(password);
        await waitForConsole(console, atShell, 'Wait for the guest to authenticate');
        await verifyIdentity(console);
      } finally {
        await console.close();
      }
    });

    await test.step('Reconnect and confirm the authenticated guest session', async () => {
      const console = await openConsole(page, transport);
      try {
        await console.press('Enter');
        await waitForConsole(console, atShell, 'Wait for the reconnected guest shell');
        await verifyIdentity(console);
        console.resetOutput();
        await console.typeLine('exit');
        await waitForConsole(console, atLogin, 'Restore the guest login prompt for the next run');
      } finally {
        await console.close();
      }
    });
  });
}
