import { execFile } from 'node:child_process';
import { constants, copyFile, mkdtemp, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';

import { expectOsacCommandSucceeded, runOsacCommand } from './cli';

const sshKeySecretSuffix = '-ssh-key';

export const tenantSshKeyName = (tenantName: string): string =>
  `${tenantName}${sshKeySecretSuffix}`;

export const createTenantSshKey = async (
  tenantName: string,
  privateKeyFile?: string,
): Promise<string> => {
  const secretName = tenantSshKeyName(tenantName);
  const temporaryDirectory = await mkdtemp(path.join(tmpdir(), 'osac-tenant-ssh-'));
  const key = path.join(temporaryDirectory, 'id_ed25519');

  try {
    await promisify(execFile)(
      'ssh-keygen',
      ['-q', '-t', 'ed25519', '-N', '', '-C', 'osac-vm-flow-e2e', '-f', key],
      { timeout: 10_000 },
    );
    const result = await runOsacCommand([
      '--tenant',
      tenantName,
      'create',
      'secret',
      '--name',
      secretName,
      '--type',
      'ssh-public-key',
      '--from-file',
      `public_key=${key}.pub`,
    ]);
    expectOsacCommandSucceeded(result, `Create SSH public-key Secret '${secretName}'`);
    if (privateKeyFile) {
      await copyFile(key, privateKeyFile, constants.COPYFILE_EXCL);
    }
    return secretName;
  } finally {
    await rm(temporaryDirectory, { force: true, recursive: true });
  }
};

export const deleteTenantSshKey = async (tenantName: string): Promise<void> => {
  const secretName = tenantSshKeyName(tenantName);
  const existingResult = await runOsacCommand([
    '--tenant',
    tenantName,
    'get',
    'secret',
    secretName,
    '--output',
    'json',
  ]);
  expectOsacCommandSucceeded(existingResult, `Get SSH public-key Secret '${secretName}'`);

  const existingSecrets: unknown = JSON.parse(existingResult.stdout);
  if (Array.isArray(existingSecrets) && existingSecrets.length === 0) {
    return;
  }

  const result = await runOsacCommand(['--tenant', tenantName, 'delete', 'secret', secretName]);
  expectOsacCommandSucceeded(result, `Delete SSH public-key Secret '${secretName}'`);
};
