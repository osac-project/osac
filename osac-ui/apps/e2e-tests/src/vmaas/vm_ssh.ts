import { expect } from '@playwright/test';
import { execFile } from 'node:child_process';
import { access, mkdtemp, rm } from 'node:fs/promises';
import { isIPv4 } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { promisify } from 'node:util';

const run = promisify(execFile);

// Only report fixed messages: OpenSSH diagnostics can contain hostnames, users and key paths.
export const sshFailureReason = (failure: { stderr?: string; killed?: boolean }): string => {
  const message = failure.stderr ?? '';
  if (/host key verification failed|remote host identification has changed/i.test(message)) {
    return 'SSH host key verification failed';
  }
  if (/load key |identity file .* not accessible|unprotected private key file/i.test(message)) {
    return 'SSH could not load the private key';
  }
  if (/permission denied \([^)]*publickey/i.test(message)) {
    return 'SSH authentication rejected; check the guest username and registered key';
  }
  if (/connection refused/i.test(message)) {
    return 'SSH connection refused on port 22';
  }
  if (/no route to host|network is unreachable/i.test(message)) {
    return 'SSH network path to the VM is unreachable';
  }
  if (failure.killed || /timed out/i.test(message)) {
    return 'SSH timed out; check connectivity and TCP 22 ingress';
  }
  return 'SSH command failed';
};

export const expectVmSshLogin = async (address: string, key: string): Promise<void> => {
  if (!isIPv4(address)) {
    throw new Error('SSH requires a VM external IPv4 address.');
  }
  await access(key).catch(() => {
    throw new Error('VM SSH private key is missing or inaccessible.');
  });
  const user = process.env.OSAC_VM_SSH_USER || 'fedora';
  const directory = await mkdtemp(join(tmpdir(), 'osac-vm-ssh-'));
  try {
    // Trust the new guest on first contact and pin its host key across retries.
    const args = [
      '-F',
      '/dev/null',
      '-o',
      'BatchMode=yes',
      '-o',
      'IdentityAgent=none',
      '-o',
      'IdentitiesOnly=yes',
      '-o',
      'PreferredAuthentications=publickey',
      '-o',
      'ConnectTimeout=5',
      '-o',
      'StrictHostKeyChecking=accept-new',
      '-o',
      `UserKnownHostsFile="${join(directory, 'known_hosts')}"`,
      '-i',
      key,
      '-l',
      user,
      address,
      'whoami',
    ];
    await expect
      .poll(
        async () => {
          try {
            const { stdout } = await run('ssh', args, {
              timeout: 10_000,
              env: { ...process.env, LC_ALL: 'C' },
            });
            return stdout.trim() === user ? 'authenticated' : 'unexpected guest user';
          } catch (error) {
            // Cloud-init can still be installing the key after the VM reports Running.
            const failure = error as NodeJS.ErrnoException & { killed?: boolean; stderr?: string };
            if (failure.code === 'ENOENT') {
              throw new Error('OpenSSH client is required for VM login.');
            }
            return sshFailureReason(failure);
          }
        },
        { timeout: 120_000, intervals: [5_000], message: 'Verify SSH login as the VM guest user' },
      )
      .toBe('authenticated');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
};
