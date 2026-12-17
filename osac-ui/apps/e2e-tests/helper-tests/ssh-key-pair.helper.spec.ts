import { expect, test } from '@playwright/test';
import { createPublicKey, sign, verify } from 'node:crypto';
import { access, readFile, stat } from 'node:fs/promises';
import path from 'node:path';

import { withGeneratedSshKeyPair } from '../../../libs/test-utils/src/ssh_key_pair';

for (const fail of [false, true]) {
  test(`generates a matching Ed25519 pair and removes it after ${fail ? 'failure' : 'success'}`, async () => {
    let directory = '';
    const action = withGeneratedSshKeyPair(async (pair) => {
      directory = path.dirname(pair.privateKeyFile);
      expect((await stat(directory)).mode & 0o777).toBe(0o700);
      expect((await stat(pair.privateKeyFile)).mode & 0o777).toBe(0o600);
      const privateKey = await readFile(pair.privateKeyFile);
      const publicKey = createPublicKey({ key: privateKey, format: 'pem' });
      const blob = Buffer.from(pair.publicKey.split(' ')[1], 'base64');
      const typeLength = blob.readUInt32BE();
      expect(blob.subarray(4, 4 + typeLength).toString()).toBe('ssh-ed25519');
      expect(blob.readUInt32BE(4 + typeLength)).toBe(32);
      expect(blob.subarray(8 + typeLength).toString('base64url')).toBe(
        publicKey.export({ format: 'jwk' }).x,
      );
      const challenge = Buffer.from('OSAC test key-pair verification');
      expect(verify(null, challenge, publicKey, sign(null, challenge, privateKey))).toBe(true);
      expect(await readFile(pair.publicKeyFile, 'utf8')).toBe(`${pair.publicKey}\n`);
      expect(pair.publicKey).not.toMatch(/[\r\n]/);
      if (fail) {
        throw new Error('Simulated browser failure');
      }
    });
    if (fail) {
      await expect(action).rejects.toThrow('Simulated browser failure');
    } else {
      await action;
    }
    await expect(access(directory)).rejects.toMatchObject({ code: 'ENOENT' });
  });
}
