import { describe, expect, it } from 'vitest';

import { isValidSshPublicKey, isValidSshPublicKeyBundle } from './credentialValidation';

describe('isValidSshPublicKey', () => {
  it('accepts empty values', () => {
    expect(isValidSshPublicKey('')).toBe(true);
    expect(isValidSshPublicKey(undefined)).toBe(true);
  });

  it('accepts supported key types', () => {
    expect(
      isValidSshPublicKey(
        'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBJACfzqANDyW1ygNn0FWP7YBZ6XLt+XPGpSw5PyknOW user@host',
      ),
    ).toBe(true);
  });

  it('rejects malformed keys', () => {
    expect(isValidSshPublicKey('not-a-key')).toBe(false);
  });
});

describe('isValidSshPublicKeyBundle', () => {
  const keyOne =
    'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHPBQN+RDM8RDva2iiZjnuOYGGdFUI4t4bX1JefSZWgo ci-osac-multi-key-one@example.com';
  const keyTwo =
    'ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC80pJWfdJzXvo3SIsL+85IOpR+bK4+LRpIJxtPBqfIz+c2ILqSbMdhNt3pjl9j1YcjEa9HRWVLqryY5MYFKnsaFZWnLGBImPe7OQyIBn5gCsDLjiayH3cFo3ogCiqhyOVQUhl+x84zJXaWv/+acL571DENvu4PD/v8gR/MimVOt/jSWBs1RjecTEvCP8xdDdWqNioU3q0yzCDnRt9MHhDq1xbNyjo03TGSju8jCZeZJDtcebCSjzVYfmFfvBLBGhOyGCGU3Nf46EplEf87s/Zf6GwUzUSpICNLcflCnC8mRw9C1Q4Qg57jKfqYZIETuxFfLzZ96bsw19sFZ4sIKlPr ci-osac-multi-key-two@example.com';

  it('accepts a single key unchanged', () => {
    expect(isValidSshPublicKeyBundle(keyOne)).toBe(true);
  });

  it('accepts a two-key bundle, one per line', () => {
    expect(isValidSshPublicKeyBundle(`${keyOne}\n${keyTwo}`)).toBe(true);
  });

  it('accepts CRLF line endings and blank filler lines', () => {
    expect(isValidSshPublicKeyBundle(`${keyOne}\r\n\r\n${keyTwo}\r\n`)).toBe(true);
  });

  it('accepts empty values, deferring to the required-field check', () => {
    expect(isValidSshPublicKeyBundle('')).toBe(true);
    expect(isValidSshPublicKeyBundle(undefined)).toBe(true);
  });

  it('rejects an invalid second line', () => {
    expect(isValidSshPublicKeyBundle(`${keyOne}\nnot-a-key`)).toBe(false);
  });

  it('rejects more than ten keys', () => {
    const bundle = Array.from({ length: 11 }, () => keyOne).join('\n');
    expect(isValidSshPublicKeyBundle(bundle)).toBe(false);
  });

  it('rejects bundles larger than 16 KiB', () => {
    const longLine = `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAA${'A'.repeat(4000)} comment`;
    const bundle = Array.from({ length: 10 }, () => longLine).join('\n');
    expect(isValidSshPublicKeyBundle(bundle)).toBe(false);
  });

  it('rejects blank-only values', () => {
    expect(isValidSshPublicKeyBundle(' \n\n \t ')).toBe(false);
  });
});
