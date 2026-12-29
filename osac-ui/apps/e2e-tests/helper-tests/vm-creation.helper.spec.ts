/**
 * beforeEach copies process.env, clears OSAC_CLI_CONFIG, and sets OSAC_CLI_PATH to mock-osac.sh.
 * mockStatus sets OSAC_CLI_TEST_OUTPUT to the VM JSON; individual tests can override it.
 * The CLI state test sets OSAC_CLI_TEST_STATE for `describe`, and the delayed-IP test sets
 * OSAC_CLI_TEST_FIRST_READ for an initially incomplete `get` response.
 * Tenant SSH key tests set OSAC_CLI_TEST_PUBLIC_KEY to capture the registered public key and
 * use OSAC_CLI_TEST_FAIL to simulate a registration error. OSAC_CLI_TEST_COUNT_FILE is only
 * used by the VM deletion helper tests.
 * afterEach restores the original process.env.
 */
import { expect, test } from '@playwright/test';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readdir, rm, stat, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { promisify } from 'node:util';

import {
  type CreatedVm,
  expectComputeInstanceCreation,
  getVmExternalIp,
} from '../../../libs/osac-cli/src/compute_instance';
import { createTenantSshKey } from '../../../libs/osac-cli/src/secret';
import {
  removeTenantCredentials,
  tenantSshKeyFilePath,
} from '../../../libs/test-utils/src/tenants.page';
import {
  expectCreatedVmDetails,
  expectCreatedVmInList,
  expectVmToBeRunning,
} from '../../../libs/test-utils/src/vms.page';
import { requestsVmProject } from '../src/shared/vm_projects';
import { sshFailureReason, vmSshContext, vmTunnelTarget } from '../src/vmaas/vm_ssh';

test('distinguishes happy-flow and all-flows project selectors', () => {
  const happyFlow = ['--project=VMAAS_FULL_HAPPY_*'];
  expect(requestsVmProject(happyFlow, 'vmaas_full_happy_basic')).toBe(true);
  expect(requestsVmProject(happyFlow, 'vmaas-all-full-flows')).toBe(false);
  expect(
    requestsVmProject(['--project', 'vm-flow', 'vmaas-all-full-*'], 'vmaas-all-full-flows'),
  ).toBe(true);
  expect(
    requestsVmProject(
      ['--project=vm-flow-power-*', '--grep', 'vmaas_full_happy_basic'],
      'vmaas_full_happy_basic',
    ),
  ).toBe(false);
});

const expected = { id: 'vm-id', name: 'test-vm', instanceType: 'small', diskImage: 'fedora' };
const vm = { ...expected, internalIp: '10.0.0.1', externalIp: '192.0.2.1' };
const unassigned = { ...vm, externalIp: undefined };
const instance = {
  id: expected.id,
  metadata: { name: expected.name },
  spec: {
    instance_type: { name: expected.instanceType },
    disk_image: { name: expected.diskImage },
    network_attachments: [{ subnet: { id: 'tenant-subnet' } }],
  },
  status: {
    state: 'COMPUTE_INSTANCE_STATE_RUNNING',
    external_ip_address: vm.externalIp,
    interfaces: [{ name: 'default', ip_address: vm.internalIp }],
  },
};

const mockStatus = (overrides: Record<string, unknown> = {}) => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({
    ...instance,
    status: { ...instance.status, ...overrides },
  });
};

const originalEnv = process.env;

test.beforeEach(() => {
  process.env = { ...originalEnv };
  delete process.env.OSAC_CLI_CONFIG;
  process.env.OSAC_CLI_PATH = fileURLToPath(new URL('./mock-osac.sh', import.meta.url));
  mockStatus();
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

test('prefers the address reported for the VM subnet over the default interface', async () => {
  mockStatus({
    compute_network_attachment_statuses: [
      { subnet_ref: 'other-subnet', ip_address: '10.0.0.3' },
      { subnet_ref: 'tenant-subnet', ip_address: '10.0.0.2' },
    ],
  });
  await expect(expectComputeInstanceCreation('test-tenant', expected)).resolves.toMatchObject({
    internalIp: '10.0.0.2',
    externalIp: '192.0.2.1',
  });
});

test('uses the default interface when attachment status is absent', async () => {
  await expect(expectComputeInstanceCreation('test-tenant', expected)).resolves.toEqual(vm);
});

test('rejects a different VM with the same name', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify({ ...instance, id: 'other-id' });
  await expect(expectComputeInstanceCreation('test-tenant', expected)).rejects.toThrow(/other-id/);
  await expect(getVmExternalIp('test-tenant', unassigned)).rejects.toMatchObject({
    matcherResult: { expected: vm.id, actual: 'other-id' },
  });
});

test('rejects a running VM with a different disk image', async () => {
  await expect(
    expectComputeInstanceCreation('test-tenant', { ...expected, diskImage: 'other' }),
  ).rejects.toThrow(/diskImage/);
});

test('rejects a stale describe state even when get reports Running', async () => {
  process.env.OSAC_CLI_TEST_STATE = 'STOPPED';
  await expect(expectComputeInstanceCreation('test-tenant', expected)).rejects.toThrow(/STOPPED/);
});

test('checks CLI fields on the named VM row even when another VM matches', async ({ page }) => {
  const row = (name: string, image: string) => `<tr>
    <td data-label="Name">${name}</td><td data-label="Status">Running</td>
    <td data-label="Instance type">small</td><td data-label="Disk image">${image}</td>
    <td data-label="External IP">192.0.2.1</td></tr>`;
  await page.setContent(`
    <button id="list-view" aria-pressed="true">List</button>
    <table role="grid" aria-label="Virtual machines"><tbody>
      ${row('other-vm', 'other')}${row('test-vm', 'fedora')}
    </tbody></table>`);
  const vmRow = await expectVmToBeRunning(page, vm.name);
  const checkRow = (data: CreatedVm) => expectCreatedVmInList(vmRow, 'test-tenant', data, 500);
  await checkRow(vm);
  await expect(checkRow(unassigned)).resolves.toBe(vm.externalIp);
  await vmRow.getByText('192.0.2.1').evaluate((cell) => {
    cell.textContent = '—';
  });
  await expect(checkRow(unassigned)).rejects.toThrow(/External IP/);
  mockStatus({ external_ip_address: undefined });
  await expect(checkRow(unassigned)).resolves.toBeUndefined();
  await expect(checkRow(vm)).rejects.toThrow(/External IP/);
  await expect(checkRow({ ...vm, diskImage: 'other' })).rejects.toThrow(/Disk image/);
});

test('rechecks the CLI when the VM list shows the external IP first', async ({
  page,
}, testInfo) => {
  process.env.OSAC_CLI_TEST_FIRST_READ = testInfo.outputPath('first-read');
  await page.setContent(`<table><tbody><tr>
    <td data-label="Instance type">small</td><td data-label="Disk image">fedora</td>
    <td data-label="External IP">192.0.2.1</td>
  </tr></tbody></table>`);
  const row = page.getByRole('row');
  await expect(expectCreatedVmInList(row, 'test-tenant', unassigned, 2000)).resolves.toBe(
    vm.externalIp,
  );
});

test('matches CLI configuration and addresses in their respective VM details fields', async ({
  page,
}) => {
  await page.setContent(`
    <dl><div><dt>Instance type</dt><dd>small<button aria-label="Edit"></button></dd></div>
        <div><dt>Disk image</dt><dd>fedora</dd></div></dl>
    <dl><div><dt>External IP</dt><dd>
      <div id="external-ip">
        <div id="external-ip-value">192.0.2.1</div>
        <div><div class="pf-v6-l-flex"><button>Detach</button></div></div>
      </div>
    </dd></div></dl>
    <table aria-label="Networking"><tbody><tr>
      <td data-label="Internal IP">10.0.0.1</td>
    </tr></tbody></table>
  `);
  const checkDetails = (data: CreatedVm) => expectCreatedVmDetails(page, 'test-tenant', data, 500);
  await checkDetails(vm);
  await expect(checkDetails({ ...vm, instanceType: 'sm' })).rejects.toThrow(/Instance type/);
  await expect(checkDetails({ ...vm, internalIp: vm.externalIp })).rejects.toThrow(/Internal IP/);
  await expect(checkDetails({ ...vm, externalIp: vm.internalIp })).rejects.toThrow(/External IP/);
  mockStatus({ external_ip_address: undefined });
  await expect(checkDetails(unassigned)).rejects.toThrow(/External IP/);
  const externalIp = page.locator('#external-ip');
  const value = externalIp.locator('#external-ip-value');
  await value.evaluate((element) => {
    element.textContent = 'Loading';
  });
  await expect(checkDetails(unassigned)).rejects.toThrow(/External IP/);
  await value.evaluate((element) => {
    element.textContent = '';
    element.setAttribute('hidden', '');
  });
  await checkDetails(unassigned);

  // Older deployments use the PatternFly layout and may still display a dash.
  await value.evaluate((element) => {
    element.parentElement?.classList.add('pf-v6-l-flex');
    element.removeAttribute('id');
    element.removeAttribute('hidden');
    element.textContent = '-';
  });
  await checkDetails(unassigned);
  await externalIp.getByText('-', { exact: true }).evaluate((element) => {
    element.textContent = 'Loading';
  });
  await expect(checkDetails(unassigned)).rejects.toThrow(/External IP/);
  await externalIp.getByText('Loading').evaluate((element) => element.remove());
  await externalIp.getByRole('button').evaluate((element) => {
    element.textContent = 'Attach external IP';
  });
  await checkDetails(unassigned);
  mockStatus();
  await expect(checkDetails(unassigned)).rejects.toThrow(/External IP/);
  await externalIp.evaluate((element, address) => {
    setTimeout(() => {
      const value = document.createElement('div');
      value.textContent = address;
      element.prepend(value);
    }, 150);
  }, vm.externalIp);
  await expectCreatedVmDetails(page, 'test-tenant', unassigned);
  mockStatus({ external_ip_address: undefined });
  await externalIp.evaluate((element) => element.closest('dl')?.remove());
  await expect(checkDetails(unassigned)).rejects.toThrow(/External IP/);
});

test('accepts a running VM with only an internal address', async () => {
  mockStatus({ external_ip_address: undefined });
  await expect(expectComputeInstanceCreation('test-tenant', expected)).resolves.toEqual(unassigned);
});

test('still requires an internal address when an external address is assigned', async () => {
  mockStatus({ interfaces: [] });
  await expect(expectComputeInstanceCreation('test-tenant', expected, 500)).rejects.toThrow(
    /hasInternalIPv4/,
  );
});

test('rejects a malformed external address when assigned', async () => {
  mockStatus({ external_ip_address: '-' });
  await expect(expectComputeInstanceCreation('test-tenant', expected, 500)).rejects.toThrow(
    /externalIpValidIfAssigned/,
  );
});
