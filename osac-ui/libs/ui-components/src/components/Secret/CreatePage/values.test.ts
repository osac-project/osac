import { create } from '@bufbuild/protobuf';
import { assert, describe, expect, it } from 'vitest';

import { SecretSchema, SecretType } from '@osac/types';

import { buildSecretCreatePayload } from './payload';
import { getSecretValues } from './values';
import { getSecretTypeDataKeys } from '../utils';

describe('Windows user-data values', () => {
  it('initializes a Windows secret with its required userdata key', () => {
    const values = getSecretValues('windows');
    expect(values.type).toBe(SecretType.WINDOWS_USER_DATA);
    expect(values.data.map(({ key }) => key)).toEqual(['userdata']);
  });

  it('hydrates userdata first without losing its bytes or additional keys', () => {
    const bytes = new TextEncoder().encode('<unattend>café</unattend>');
    const values = getSecretValues(
      null,
      create(SecretSchema, {
        type: SecretType.WINDOWS_USER_DATA,
        data: { extra: new Uint8Array([42]), userdata: bytes },
      }),
    );
    expect(values.data.map(({ key }) => key)).toEqual(['userdata', 'extra']);
    const data = buildSecretCreatePayload(values).data;
    assert(data, 'Expected the hydrated Secret payload to contain data');
    expect(Object.keys(data)).toEqual(['userdata', 'extra']);
    expect(Array.from(data.userdata)).toEqual(Array.from(bytes));
    expect(Array.from(data.extra)).toEqual([42]);
  });

  it('identifies the Windows userdata key for secret cards', () => {
    expect(getSecretTypeDataKeys(SecretType.WINDOWS_USER_DATA)).toBe('userdata');
  });
});
