import { generateKeyPairSync } from 'node:crypto';
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises';
import { homedir } from 'node:os';
import path from 'node:path';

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
): Promise<T> => {
  const temporaryRoot = path.join(homedir(), 'tmp');
  await mkdir(temporaryRoot, { recursive: true, mode: 0o700 });
  const temporaryDirectory = await mkdtemp(path.join(temporaryRoot, 'osac-tenant-ssh-'));
  const publicKeyFile = path.join(temporaryDirectory, 'id_ed25519.pub');
  const privateKeyFile = path.join(temporaryDirectory, 'id_ed25519.der');
  const failures: unknown[] = [];
  let privateKey: Buffer | undefined;

  try {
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
    throw error;
  } finally {
    privateKey?.fill(0);
    await rm(temporaryDirectory, { force: true, recursive: true }).catch((error: unknown) => {
      throw new AggregateError([...failures, error], 'Failed to remove temporary SSH-key files.');
    });
  }
};
