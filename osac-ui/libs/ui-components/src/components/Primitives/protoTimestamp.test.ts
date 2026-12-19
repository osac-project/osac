import { describe, expect, it } from 'vitest';

import { isProtoTimestamp, toDate } from './protoTimestamp';

describe('isProtoTimestamp', () => {
  it('accepts a timestamp without nanos', () => {
    expect(isProtoTimestamp({ seconds: 1n })).toBe(true);
  });

  it('accepts a timestamp with nanos', () => {
    expect(isProtoTimestamp({ seconds: 1n, nanos: 500 })).toBe(true);
  });

  it('rejects objects without seconds', () => {
    expect(isProtoTimestamp({ nanos: 500 })).toBe(false);
    expect(isProtoTimestamp({})).toBe(false);
  });

  it('rejects non-objects', () => {
    expect(isProtoTimestamp(undefined)).toBe(false);
    expect(isProtoTimestamp(null)).toBe(false);
    expect(isProtoTimestamp('1')).toBe(false);
  });
});

describe('toDate', () => {
  it('uses nanoseconds when present', () => {
    expect(toDate({ seconds: 10n, nanos: 500_000_000 })?.getTime()).toBe(10_500);
  });

  it('defaults missing nanos to zero', () => {
    expect(toDate({ seconds: 10n })?.getTime()).toBe(10_000);
  });

  it('returns undefined for invalid input', () => {
    expect(toDate(undefined)).toBeUndefined();
    expect(toDate('not a date')).toBeUndefined();
  });
});
