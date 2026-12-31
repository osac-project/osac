import { execFile } from 'node:child_process';
import { generateKeyPairSync } from 'node:crypto';
import { constants, copyFile, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';

export interface TestSshKeyPair {
  publicKey: string;
  publicKeyFile: string;
  privateKeyFile: string;
}

const encodeSshField = (value: Buffer): Buffer => {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(value.length);
  return Buffer.concat([length, value]);
};

/** Keep generated credentials local and remove both files even when the browser flow fails. */
export const withGeneratedSshKeyPair = async <T>(
  action: (pair: TestSshKeyPair) => Promise<T>,
  { retainPrivateKeyAt }: { retainPrivateKeyAt?: string } = {},
): Promise<T> => {
  const temporaryDirectory = await mkdtemp(path.join(tmpdir(), 'osac-tenant-ssh-'));
  const publicKeyFile = path.join(temporaryDirectory, 'id_ed25519.pub');
  const privateKeyFile = path.join(temporaryDirectory, 'id_ed25519.der');
  const failures: unknown[] = [];
  let privateKey: Buffer | undefined;
  let savedPrivateKey: string | undefined;

  try {
    if (retainPrivateKeyAt) {
      // Node does not export the OpenSSH private-key format needed for guest login.
      const openSshKey = path.join(temporaryDirectory, 'id_ed25519');
      await promisify(execFile)(
        'ssh-keygen',
        ['-q', '-t', 'ed25519', '-N', '', '-C', 'osac-vm-flow-e2e', '-f', openSshKey],
        { timeout: 10_000 },
      );
      const publicKey = (await readFile(publicKeyFile, 'utf8')).trim();
      await copyFile(openSshKey, retainPrivateKeyAt, constants.COPYFILE_EXCL);
      savedPrivateKey = retainPrivateKeyAt;
      return await action({ publicKey, publicKeyFile, privateKeyFile: openSshKey });
    }
    const pair = generateKeyPairSync('ed25519');
    const encodedPublicKey = Buffer.from(pair.publicKey.export({ format: 'der', type: 'spki' }));
    const publicKeyBlob = Buffer.concat([
      encodeSshField(Buffer.from('ssh-ed25519')),
      encodeSshField(encodedPublicKey.subarray(encodedPublicKey.length - 32)),
    ]);
    const publicKey = `ssh-ed25519 ${publicKeyBlob.toString('base64')} osac-vm-flow-e2e`;
    privateKey = pair.privateKey.export({ format: 'der', type: 'pkcs8' });
    await writeFile(privateKeyFile, privateKey, { mode: 0o600 });
    await writeFile(publicKeyFile, `${publicKey}\n`, {
      mode: 0o600,
    });
    return await action({ publicKey, publicKeyFile, privateKeyFile });
  } catch (error) {
    failures.push(error);
    if (savedPrivateKey) {
      await rm(savedPrivateKey, { force: true }).catch((cleanupError: unknown) => {
        failures.push(cleanupError);
        throw new AggregateError(failures, 'Failed to remove the retained SSH private key.');
      });
    }
    throw error;
  } finally {
    privateKey?.fill(0);
    await rm(temporaryDirectory, { force: true, recursive: true }).catch((error: unknown) => {
      throw new AggregateError([...failures, error], 'Failed to remove temporary SSH-key files.');
    });
  }
};
