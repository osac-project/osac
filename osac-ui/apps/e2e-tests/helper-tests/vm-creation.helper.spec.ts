import { expect, test } from '@playwright/test';
import { fileURLToPath } from 'node:url';

import { expectComputeInstanceCreation } from '../../../libs/osac-cli/src/compute_instance';
import { expectVmIpAddresses } from '../../../libs/test-utils/src/vms.page';

const expected = { instanceType: 'small', diskImage: 'fedora' };
const instance = {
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
  await expect(expectComputeInstanceCreation('test-tenant', 'test-vm', expected)).resolves.toEqual({
    internalIp: '10.0.0.2',
    externalIp: '192.0.2.1',
  });
});

test('uses the default interface when attachment status is absent', async () => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  await expect(expectComputeInstanceCreation('test-tenant', 'test-vm', expected)).resolves.toEqual({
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

test('matches CLI addresses only in their respective VM details fields', async ({ page }) => {
  process.env.OSAC_CLI_TEST_OUTPUT = JSON.stringify(instance);
  const ips = await expectComputeInstanceCreation('test-tenant', 'test-vm', expected);
  await page.setContent(`
    <dl><div><dt>External IP</dt><dd><div>192.0.2.1</div><button>Detach</button></dd></div></dl>
    <table aria-label="Networking"><tbody><tr>
      <td data-label="Internal IP">10.0.0.1</td>
    </tr></tbody></table>
  `);
  await expectVmIpAddresses(page, ips);
  await expect(
    expectVmIpAddresses(page, { ...ips, internalIp: ips.externalIp }, 500),
  ).rejects.toThrow(/Internal IP/);
  await expect(
    expectVmIpAddresses(page, { ...ips, externalIp: ips.internalIp }, 500),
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
