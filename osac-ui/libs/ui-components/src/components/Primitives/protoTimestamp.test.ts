import { create } from '@bufbuild/protobuf';
import { TimestampSchema, timestampNow } from '@bufbuild/protobuf/wkt';
import { describe, expect, it } from 'vitest';

import { toDate } from './protoTimestamp';

describe('toDate', () => {
  it('uses nanoseconds when present', () => {
    expect(toDate(create(TimestampSchema, { seconds: 10n, nanos: 500_000_000 }))?.getTime()).toBe(
      10_500,
    );
  });

  it('defaults missing nanos to zero', () => {
    expect(toDate(create(TimestampSchema, { seconds: 10n }))?.getTime()).toBe(10_000);
  });

  it('parses generated timestamps such as timestampNow()', () => {
    const now = timestampNow();
    expect(toDate(now)?.getTime()).toBe(
      Number(now.seconds) * 1000 + Math.floor(now.nanos / 1_000_000),
    );
  });

  it('returns undefined for invalid input', () => {
    expect(toDate(undefined)).toBeUndefined();
    expect(toDate('not a date')).toBeUndefined();
    expect(toDate('')).toBeUndefined();
  });
});
