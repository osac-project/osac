import { describe, expect, it } from 'vitest';

import { toRequestBody } from './payload';
import { getBareMetalInstanceTypeValues } from './values';

describe('BareMetalInstanceType payload', () => {
  it('defaults Secure Boot support to false and includes it on create', () => {
    const values = getBareMetalInstanceTypeValues();

    expect(values.spec.uefiSecureBootSupported).toBe(false);
    expect(toRequestBody(values, { isCreate: true }).spec?.hardware).toMatchObject({
      uefiSecureBootSupported: false,
    });
  });

  it('includes declared Secure Boot support on create', () => {
    const values = getBareMetalInstanceTypeValues();
    values.spec.uefiSecureBootSupported = true;

    expect(toRequestBody(values, { isCreate: true }).spec?.hardware).toMatchObject({
      uefiSecureBootSupported: true,
    });
  });

  it('omits Secure Boot support from update payloads', () => {
    const values = getBareMetalInstanceTypeValues();
    values.spec.uefiSecureBootSupported = true;

    expect(toRequestBody(values, { isCreate: false }).spec?.hardware).not.toHaveProperty(
      'uefiSecureBootSupported',
    );
  });
});
