import { expect } from '@playwright/test';
import { execFile } from 'node:child_process';
import { access, mkdtemp, rm } from 'node:fs/promises';
import { isIPv4 } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { promisify } from 'node:util';

const run = promisify(execFile);

export const expectVmSshLogin = async (address: string, key: string): Promise<void> => {
  if (!isIPv4(address)) {
    throw new Error('SSH requires a VM external IPv4 address.');
  }
  await access(key);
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
            const { stdout } = await run('ssh', args, { timeout: 10_000 });
            return stdout.trim() === user ? 'authenticated' : 'unexpected guest user';
          } catch (error) {
            // Cloud-init can still be installing the key after the VM reports Running.
            const failure = error as NodeJS.ErrnoException & { killed?: boolean };
            if (failure.code === 'ENOENT') {
              throw new Error('OpenSSH client is required for VM login.');
            }
            return failure.killed ? 'SSH timed out' : 'SSH connection or login failed';
          }
        },
        { timeout: 120_000, intervals: [5_000], message: 'Verify SSH login as the VM guest user' },
      )
      .toBe('authenticated');
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
};
