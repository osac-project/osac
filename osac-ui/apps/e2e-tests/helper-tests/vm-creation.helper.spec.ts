import { expect, test } from '@playwright/test';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, stat } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

import { expectComputeInstanceCreation } from '../../../libs/osac-cli/src/compute_instance';
import { createTenantSshKey } from '../../../libs/osac-cli/src/secret';
import {
  removeTenantCredentials,
  tenantSshKeyFilePath,
} from '../../../libs/test-utils/src/tenants.page';
import {
  expectCreatedVmDetails,
  expectCreatedVmInList,
} from '../../../libs/test-utils/src/vms.page';
import { sshFailureReason } from '../src/vmaas/vm_ssh';

const expected = { id: 'vm-id', instanceType: 'small', diskImage: 'fedora' };
const instance = {
  id: expected.id,
  metadata: { name: 'test-vm' },
  spec: {
    instance_type: { name: expected.instanceType },
    disk_image: { name: expected.diskImage },
    network_attachments: [{ subnet: { id: 'tenant-subnet' } }],
  },
  status: {
    state: 'COMPUTE_INSTANCE_STATE_RUNNING',
    external_ip_address: '192.0.2.1',
    interfaces: [{ name: 'default', ip_address: '10.0.0.1' }],
  },
};

const originalEnv = process.env;

test.beforeEach(() => {
  process.env = { ...originalEnv };
  delete process.env.OSAC_CLI_CONFIG;
  process.env.OSAC_CLI_PATH = fileURLToPath(new URL('./mock-osac.sh', import.meta.url));
});

test.afterEach(() => {
  process.env = originalEnv;
});

test('distinguishes SSH failures without exposing connection details', () => {
  for (const [diagnostic, reason] of [
    ['Permission denied (publickey).', 'authentication rejected'],
    ['Connection refused', 'connection refused'],
    ['No route to host', 'unreachable'],
    ['Connection timed out', 'timed out'],
    ['Host key verification failed.', 'host key verification failed'],
    ['Load key "/example/key": invalid format', 'could not load'],
    ['unknown error', 'command failed'],
  ]) {
    const message = sshFailureReason({ stderr: `guest@example.invalid: ${diagnostic}` });
    expect(message).toContain(reason);
    expect(message).not.toContain('example');
  }
});

test('ordinary tenant setup registers only the public key and removes the temporary pair', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'osac-key-test-'));
  try {
    process.env.TMPDIR = directory;
    process.env.OSAC_CLI_TEST_PUBLIC_KEY = join(directory, 'registered.pub');
    await createTenantSshKey('test-tenant');
    expect(await readdir(directory)).toEqual(['registered.pub']);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('keeps the private key matching the public key registered through the CLI', async () => {
  const directory = await mkdtemp(join(tmpdir(), 'osac-key-test-'));
  try {
    process.env.OSAC_E2E_CREDENTIALS_DIR = directory;
    const key = tenantSshKeyFilePath('test-tenant');
    await mkdir(dirname(key), { mode: 0o700 });
    const registered = join(directory, 'registered.pub');
    process.env.OSAC_CLI_TEST_PUBLIC_KEY = registered;
    await createTenantSshKey('test-tenant', key);
    expect((await stat(key)).mode & 0o777).toBe(0o600);
    const { stdout } = await promisify(execFile)('ssh-keygen', ['-y', '-f', key]);
    expect((await readFile(registered, 'utf8')).split(' ')[1]).toBe(stdout.trim().split(' ')[1]);
    await removeTenantCredentials('test-tenant');
    await expect(stat(key)).rejects.toMatchObject({ code: 'ENOENT' });
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test('prefers the address reported for the VM subnet over the default interface', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({
    ...instance,
    status: {
      ...instance.status,
      compute_network_attachment_statuses: [
        { subnet_ref: 'tenant-subnet', ip_address: '10.0.0.2' },
      ],
    },
  });
  await expect(
    expectComputeInstanceCreation('test-tenant', 'test-vm', expected),
  ).resolves.toMatchObject({
    internalIp: '10.0.0.2',
    externalIp: '192.0.2.1',
  });
});

test('uses the default interface when attachment status is absent', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  await expect(expectComputeInstanceCreation('test-tenant', 'test-vm', expected)).resolves.toEqual({
    name: 'test-vm',
    instanceType: 'small',
    diskImage: 'fedora',
    internalIp: '10.0.0.1',
    externalIp: '192.0.2.1',
  });
});

test('rejects a running VM with a different disk image', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  await expect(
    expectComputeInstanceCreation('test-tenant', 'test-vm', { ...expected, diskImage: 'other' }),
  ).rejects.toThrow(/diskImage/);
});

test('rejects a stale describe state even when get reports Running', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  process.env.OSAC_CLI_TEST_STATE = 'STOPPED';
  await expect(expectComputeInstanceCreation('test-tenant', 'test-vm', expected)).rejects.toThrow(
    /STOPPED/,
  );
});

test('checks CLI fields on the named VM row even when another VM matches', async ({ page }) => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  const vm = await expectComputeInstanceCreation('test-tenant', 'test-vm', expected);
  const row = (name: string, image: string) => `<tr>
    <td data-label="Name">${name}</td><td data-label="Status">Running</td>
    <td data-label="Instance type">small</td><td data-label="Disk image">${image}</td>
    <td data-label="External IP">192.0.2.1</td></tr>`;
  await page.setContent(`
    <button id="list-view" aria-pressed="true">List</button>
    <table role="grid" aria-label="Virtual machines"><tbody>
      ${row('other-vm', 'other')}${row('test-vm', 'fedora')}
    </tbody></table>`);
  await expectCreatedVmInList(page, vm);
  await expect(expectCreatedVmInList(page, { ...vm, diskImage: 'other' }, 500)).rejects.toThrow(
    /Disk image/,
  );
});

test('matches CLI configuration and addresses in their respective VM details fields', async ({
  page,
}) => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  const vm = await expectComputeInstanceCreation('test-tenant', 'test-vm', expected);
  await page.setContent(`
    <dl><div><dt>Instance type</dt><dd>small<button aria-label="Edit"></button></dd></div>
        <div><dt>Disk image</dt><dd>fedora</dd></div></dl>
    <dl><div><dt>External IP</dt><dd><div>192.0.2.1</div><button>Detach</button></dd></div></dl>
    <table aria-label="Networking"><tbody><tr>
      <td data-label="Internal IP">10.0.0.1</td>
    </tr></tbody></table>
  `);
  await expectCreatedVmDetails(page, vm);
  await expect(expectCreatedVmDetails(page, { ...vm, instanceType: 'sm' }, 500)).rejects.toThrow(
    /Instance type/,
  );
  await expect(
    expectCreatedVmDetails(page, { ...vm, internalIp: vm.externalIp }, 500),
  ).rejects.toThrow(/Internal IP/);
  await expect(
    expectCreatedVmDetails(page, { ...vm, externalIp: vm.internalIp }, 500),
  ).rejects.toThrow(/External IP/);
});

test('requires a valid external address even after the VM reaches Running', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({
    ...instance,
    status: { ...instance.status, external_ip_address: '-' },
  });
  await expect(
    expectComputeInstanceCreation('test-tenant', 'test-vm', expected, 500),
  ).rejects.toThrow(/hasExternalIPv4/);
});
