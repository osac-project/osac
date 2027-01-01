/** OSAC-8906: authenticate through both guest consoles and verify access after reconnecting. */
import { test } from '@playwright/test';
import { stripVTControlCharacters } from 'node:util';

import { consoleTest, guestUser } from './console_guest.fixture';
import { testStep } from '../../../../libs/test-utils/src/general/test_progress';
import { openConsole, waitForConsole } from '../../../../libs/test-utils/src/vm_console.page';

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

      await testStep('vmaas-console', 'Log in and verify the guest user', async () => {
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

      await testStep(
        'vmaas-console',
        'Reconnect and confirm the authenticated guest session',
        async () => {
          const console = await openConsole(page, transport);
          try {
            if (transport === 'serial') {
              await console.press('Enter');
              await waitForConsole(console, atShell, 'Wait for the reconnected guest shell');
            }
            await verifyIdentity(console);
          } catch (error) {
            await console.typeLine('exit').catch(() => {});
            throw error;
          } finally {
            await console.close();
          }
        },
      );
    },
  );
}
