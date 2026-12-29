import { type Locator, type Page, expect, test } from '@playwright/test';
import { execFileSync, spawn } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { stripVTControlCharacters } from 'node:util';

import { VmConsolePage, VmDetailsActionButtons } from '../../../../libs/locators/vms';
import { type OsacCommandResult, runOsacCommand } from '../../../../libs/osac-cli/src/cli';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import { pasteConsolePassword } from '../../../../libs/test-utils/src/general/paste_console_password';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  openVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { catalogTestData, storageTierTestData, tenantName } from '../shared/test_data';

const guestUser = 'consolecheck';

const requireCliSuccess = (result: OsacCommandResult, operation: string): void => {
  if (result.exitCode === 0) {
    return;
  }
  // The CLI can print request data or credentials in its raw error text.
  const rpc =
    /rpc error: code = (Unauthenticated|PermissionDenied|InvalidArgument|NotFound|AlreadyExists|FailedPrecondition|ResourceExhausted|Aborted|DeadlineExceeded|Unavailable|Internal)\b/.exec(
      result.stderr,
    )?.[1];
  const category = rpc ? `gRPC ${rpc}` : 'CLI error';
  throw new Error(`${operation} failed (${category}, exit ${result.exitCode}).`);
};

const consoleTest = test.extend<{ guest: { password: string } }>({
  guest: [
    async ({ page }, use) => {
      const tenant = tenantName;
      if (!tenant) {
        throw new Error(
          'Set tenant_name in apps/e2e-tests/extravars.yaml for the browser console project.',
        );
      }
      const { username, password: tenantPassword } = await readTenantCredentials(
        tenantCredentialsFilePath(tenant),
      );
      await openAndLogin(page, '/', username, tenantPassword, 'tenant_admin');

      const name = `vm-console-${randomUUID()}`;
      const password = randomBytes(16).toString('hex');
      const directory = await mkdtemp(path.join(tmpdir(), 'osac-console-'));
      const userData = path.join(directory, 'userdata');
      let vmRequested = false;
      let secretRequested = false;
      const resourceExists = async (kind: 'computeinstance' | 'secret') => {
        const result = await runOsacCommand([
          '--tenant',
          tenant,
          'get',
          kind,
          '--filter',
          `this.metadata.name == "${name}"`,
          '--output',
          'json',
        ]);
        requireCliSuccess(result, `Look up console test ${kind}`);
        let resources: unknown;
        try {
          resources = JSON.parse(result.stdout);
        } catch {
          throw new Error(`Invalid JSON when listing console test ${kind}.`);
        }
        if (Array.isArray(resources)) {
          return resources.length > 0;
        }
        if (resources && typeof resources === 'object') {
          return true;
        }
        throw new Error(`Unexpected response listing console test ${kind}.`);
      };
      const removeResource = async (kind: 'computeinstance' | 'secret') => {
        if (await resourceExists(kind)) {
          const result = await runOsacCommand(['--tenant', tenant, 'delete', kind, name]);
          requireCliSuccess(result, `Delete console test ${kind}`);
          await expect.poll(() => resourceExists(kind), { timeout: 180_000 }).toBe(false);
        }
      };
      const cleanup = async () => {
        const errors: unknown[] = [];
        for (const [kind, requested] of [
          ['computeinstance', vmRequested],
          ['secret', secretRequested],
        ] as const) {
          if (requested) {
            try {
              await removeResource(kind);
            } catch (error) {
              errors.push(error);
            }
          }
        }
        if (errors.length === 1) {
          throw errors[0];
        }
        if (errors.length > 1) {
          const details = errors.map((error) =>
            error instanceof Error ? error.message : 'Unknown cleanup error.',
          );
          throw new AggregateError(errors, details.join('\n'));
        }
      };
      try {
        const hash = execFileSync('openssl', ['passwd', '-6', '-stdin'], {
          input: password + '\n',
          encoding: 'utf8',
        }).trim();
        await writeFile(
          userData,
          [
            '#cloud-config',
            'users:',
            `  - name: ${guestUser}`,
            '    shell: /bin/bash',
            '    lock_passwd: false',
            `    passwd: '${hash}'`,
          ].join('\n'),
          { mode: 0o600 },
        );

        secretRequested = true;
        const secret = await runOsacCommand([
          '--tenant',
          tenant,
          'create',
          'secret',
          '--name',
          name,
          '--type',
          'user-data',
          '--from-file',
          `userdata=${userData}`,
        ]);
        requireCliSuccess(secret, 'Create console VM user-data secret');

        vmRequested = true;
        const vm = await runOsacCommand([
          '--tenant',
          tenant,
          'create',
          'computeinstance',
          '--name',
          name,
          '--catalog-item',
          catalogTestData.name,
          '--boot-disk-size',
          '8',
          '--boot-disk-storage-tier',
          storageTierTestData.name,
          '--user-data-secret',
          name,
        ]);
        requireCliSuccess(vm, 'Create console test VM');
        await openVmsPage(page);
        await openVmDetailsPage(page, name);
        await waitForVmToBeRunning(page, name);
        await use({ password });
      } finally {
        try {
          await cleanup();
        } finally {
          await rm(directory, { recursive: true, force: true });
        }
      }
    },
    // Playwright shares this timeout between fixture setup and teardown.
    // Both delete paths include CLI calls plus a three-minute poll.
    { timeout: 900_000 },
  ],
});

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
    const pasteButton = viewer.getByRole(...VmConsolePage.paste);
    await expect(pasteButton).toBeEnabled({ timeout: 45_000 });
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
      submitPassword: async (password: string, waitForGuest: () => Promise<void>) => {
        try {
          await pasteConsolePassword(viewer, pasteButton, password, waitForGuest);
        } finally {
          // Clicking the toolbar moves focus away from the guest keyboard.
          if (transport === 'vnc') {
            await canvas.click();
          } else {
            await viewer.getByTestId('serial-console-viewer').locator('textarea').focus();
          }
        }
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

consoleTest.describe.configure({ mode: 'serial' });

for (const transport of ['serial', 'vnc'] as const) {
  consoleTest(
    `OSAC-8906 logs in through browser ${transport} and verifies access after reconnect`,
    async ({ page, guest: { password } }) => {
      test.setTimeout(360_000);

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
          await waitForConsole(
            console,
            (lines) => !lines.includes(guestUser),
            'Clear previous VNC command output',
          );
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
        let passwordSubmitted = false;
        try {
          await waitForConsole(
            console,
            (lines) => atLogin(lines) || atShell(lines),
            'Wait for the guest console after boot',
            {
              timeout: 75_000,
              onPending: transport === 'serial' ? () => console.press('Enter') : undefined,
            },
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
            (lines) => /\bpassword\s*[:;._|]*$/i.test(lines.at(-1) ?? ''),
            'Wait for the guest password prompt',
          );
          console.resetOutput();
          passwordSubmitted = true;
          await console.submitPassword(password, () =>
            waitForConsole(console, atShell, 'Wait for the guest to authenticate'),
          );
          await verifyIdentity(console);
        } catch (error) {
          if (passwordSubmitted) {
            await console.typeLine('exit').catch(() => {});
          }
          throw error;
        } finally {
          await console.close();
        }
      });

      await test.step('Reconnect and confirm the authenticated guest session', async () => {
        const console = await openConsole(page, transport);
        try {
          if (transport === 'serial') {
            await console.press('Enter');
            await waitForConsole(console, atShell, 'Wait for the reconnected guest shell');
          }
          await verifyIdentity(console);
          console.resetOutput();
          await console.typeLine('exit');
          await waitForConsole(console, atLogin, 'Restore the guest login prompt for the next run');
        } catch (error) {
          await console.typeLine('exit').catch(() => {});
          throw error;
        } finally {
          await console.close();
        }
      });
    },
  );
}
