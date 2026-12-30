/** Provision and clean up a dedicated guest for each browser console check. */
import { expect, test } from '@playwright/test';
import { execFileSync } from 'node:child_process';
import { randomBytes, randomUUID } from 'node:crypto';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';

import { type OsacCommandResult, runOsacCommand } from '../../../../libs/osac-cli/src/cli';
import { openAndLogin } from '../../../../libs/test-utils/src/general/open_and_login';
import {
  readTenantCredentials,
  tenantCredentialsFilePath,
} from '../../../../libs/test-utils/src/tenants.page';
import {
  openVmDetailsPage,
  openVmsPage,
  waitForVmToBeRunning,
} from '../../../../libs/test-utils/src/vms.page';
import { createJsonRunStateStore } from '../shared/json_run_state';
import { catalogTestData, storageTierTestData, tenantName } from '../shared/test_data';

export const guestUser = 'consolecheck';

const guestJournal =
  createJsonRunStateStore<{ tenant: string; name: string }[]>('osac-console-guests');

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

export const consoleTest = test.extend<{ guest: { password: string } }>({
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

        guestJournal.write([...guestJournal.read([]), { tenant, name }]);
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
          String(catalogTestData.fields.bootDisk.sizeGib),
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
          if (secretRequested) {
            guestJournal.write(guestJournal.read([]).filter((guest) => guest.name !== name));
          }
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
