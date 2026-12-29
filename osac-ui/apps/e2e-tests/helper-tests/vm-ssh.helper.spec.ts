/**
 * The SSH tests copy process.env before each test and restore it afterward.
 * Tenant key tests point OSAC_CLI_PATH at mock-osac.sh, clear OSAC_CLI_CONFIG,
 * set OSAC_CLI_TEST_PUBLIC_KEY to capture the registered public key, and use
 * OSAC_CLI_TEST_FAIL to simulate a registration error.
 */
import { expect, test } from '@playwright/test';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

import { createTenantSshKey } from '../../../libs/osac-cli/src/secret';
import {
  removeTenantCredentials,
  tenantSshKeyFilePath,
} from '../../../libs/test-utils/src/tenants.page';
import { sshFailureReason, vmSshContext, vmTunnelTarget } from '../src/vmaas/vm_ssh';

const originalEnv = process.env;

test.beforeEach(() => {
  process.env = { ...originalEnv };
});

test.afterEach(() => {
  process.env = originalEnv;
});

test('requires a VM kubeconfig before submitting a VM', async () => {
  delete process.env.OSAC_VM_KUBECONFIG;
  await expect(vmSshContext('unused')).rejects.toThrow(/OSAC_VM_KUBECONFIG/);
});

test('rejects a missing SSH key before querying either cluster', async () => {
  process.env.OSAC_VM_KUBECONFIG = 'unused';
  await expect(vmSshContext('')).rejects.toThrow(/VM SSH key unavailable/);
});

test('targets exactly one namespaced KubeVirt VM from the ComputeInstance lookup', () => {
  const match = {
    status: {
      virtualMachineReference: { kubeVirtVirtualMachineName: 'guest.1', namespace: 'vm-ns' },
    },
  };
  expect(vmTunnelTarget([match])).toBe('vm/guest.1/vm-ns');
  for (const items of [[], [{}], [match, match]]) {
    expect(() => vmTunnelTarget(items)).toThrow(/VM reference/);
  }
});

test('rejects unsafe VM references before constructing the SSH proxy command', () => {
  for (const [kubeVirtVirtualMachineName, namespace] of [
    ['vm; command', 'ns'],
    ['vm', 'ns/other'],
    ['vm', 'ns%h'],
  ]) {
    expect(() =>
      vmTunnelTarget([
        { status: { virtualMachineReference: { kubeVirtVirtualMachineName, namespace } } },
      ]),
    ).toThrow(/VM reference/);
  }
});

test('distinguishes SSH failures without exposing connection details', () => {
  expect(() => sshFailureReason({ code: 'ENOENT' })).toThrow(/OpenSSH client/);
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

test.describe('tenant SSH keys', () => {
  let directory: string;
  let registered: string;

  test.beforeEach(async () => {
    directory = await mkdtemp(join(tmpdir(), 'osac-key-test-'));
    registered = join(directory, 'registered.pub');
    delete process.env.OSAC_CLI_CONFIG;
    process.env.OSAC_CLI_PATH = fileURLToPath(new URL('./mock-osac.sh', import.meta.url));
    process.env.TMPDIR = directory;
    process.env.OSAC_E2E_CREDENTIALS_DIR = directory;
    process.env.OSAC_CLI_TEST_PUBLIC_KEY = registered;
  });

  test.afterEach(async () => {
    await rm(directory, { recursive: true, force: true });
  });

  test('ordinary setup registers only the public key', async () => {
    await createTenantSshKey('test-tenant');
    expect(await readdir(directory)).toEqual(['registered.pub']);
  });

  test('leaves no key files when CLI registration fails', async () => {
    process.env.OSAC_CLI_TEST_FAIL = '1';
    await expect(
      createTenantSshKey('test-tenant', { privateKeyFile: join(directory, 'key') }),
    ).rejects.toThrow(/simulated CLI failure/);
    expect(await readdir(directory)).toEqual([]);
  });

  test('preserves an existing private key and does not register a new public key', async () => {
    const key = join(directory, 'key');
    await writeFile(key, 'existing key', { mode: 0o600 });
    await expect(createTenantSshKey('test-tenant', { privateKeyFile: key })).rejects.toMatchObject({
      code: 'EEXIST',
    });
    expect(await readFile(key, 'utf8')).toBe('existing key');
    expect(await readdir(directory)).toEqual(['key']);
  });

  test('keeps the matching private key until tenant cleanup', async () => {
    const key = tenantSshKeyFilePath('test-tenant');
    await mkdir(dirname(key), { mode: 0o700 });
    await createTenantSshKey('test-tenant', { privateKeyFile: key });
    expect((await stat(key)).mode & 0o777).toBe(0o600);
    const { stdout } = await promisify(execFile)('ssh-keygen', ['-y', '-f', key]);
    expect((await readFile(registered, 'utf8')).split(' ')[1]).toBe(stdout.trim().split(' ')[1]);
    await removeTenantCredentials('test-tenant');
    await expect(stat(key)).rejects.toMatchObject({ code: 'ENOENT' });
  });
});
