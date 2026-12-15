import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { BareMetalInstanceSecureBootIntention } from '@osac/types';

import {
  formatSecureBootIntention,
  formatSecureBootRequested,
  secureBootIntentionOptions,
} from './secureBoot';

const t = ((key: string) => key) as TFunction;

describe('Secure Boot intention labels', () => {
  it('offers only Preferred, Disabled, and Required in UI order', () => {
    expect(secureBootIntentionOptions(t)).toEqual([
      { value: BareMetalInstanceSecureBootIntention.PREFERRED, label: 'Preferred' },
      { value: BareMetalInstanceSecureBootIntention.DISABLED, label: 'Disabled' },
      { value: BareMetalInstanceSecureBootIntention.REQUIRED, label: 'Required' },
    ]);
  });

  it('keeps legacy unspecified intentions visible', () => {
    expect(formatSecureBootIntention(BareMetalInstanceSecureBootIntention.UNSPECIFIED, t)).toBe(
      'Unspecified',
    );
  });

  it.each([
    [true, 'Yes'],
    [false, 'No'],
    [undefined, 'Not available'],
  ] as const)('formats provider request %s as %s', (value, expected) => {
    expect(formatSecureBootRequested(value, t)).toBe(expected);
  });
});
