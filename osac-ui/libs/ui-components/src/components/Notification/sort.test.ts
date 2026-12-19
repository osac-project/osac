import { create } from '@bufbuild/protobuf';
import { describe, expect, it } from 'vitest';

import { NotificationSchema } from '@osac/types';

import { createdMs, sortNewestFirst } from './sort';

const notification = (id: string, seconds: bigint, nanos = 0) =>
  create(NotificationSchema, {
    id,
    metadata: { creationTimestamp: { seconds, nanos } },
  });

describe('createdMs', () => {
  it('includes nanoseconds', () => {
    expect(createdMs(notification('n-1', 10n, 500_000_000))).toBe(10_500);
  });

  it('returns zero when the timestamp is missing', () => {
    expect(createdMs(create(NotificationSchema, { id: 'n-1' }))).toBe(0);
  });
});

describe('sortNewestFirst', () => {
  it('orders timestamps with nanosecond precision', () => {
    const older = notification('older', 10n, 100_000_000);
    const newer = notification('newer', 10n, 900_000_000);

    expect(sortNewestFirst([older, newer]).map(({ id }) => id)).toEqual(['newer', 'older']);
  });

  it('does not mutate the input array', () => {
    const items = [notification('older', 1n), notification('newer', 2n)];
    const snapshot = [...items];

    sortNewestFirst(items);

    expect(items).toEqual(snapshot);
  });
});
