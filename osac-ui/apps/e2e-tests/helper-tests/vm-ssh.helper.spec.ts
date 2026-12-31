/**
 * The SSH tests copy process.env before each test and restore it afterward.
 * The prerequisite tests set or clear OSAC_VM_KUBECONFIG without accessing a cluster.
 */
import { expect, test } from '@playwright/test';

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
