import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { timeAgo } from './timeAgo';
import { formatTimestamp } from '../Primitives/dateFormat';

const NOW = new Date('2026-12-15T12:00:00Z');
const HOUR_MS = 60 * 60_000;
const DAY_MS = 24 * HOUR_MS;
const secondsAgo = (ms: number) => ({
  seconds: BigInt(Math.floor((NOW.getTime() - ms) / 1000)),
  nanos: 0,
});

const t: TFunction = ((key: string, options?: { count?: number }) =>
  key.replace('{{count}}', String(options?.count ?? ''))) as never;

describe('timeAgo', () => {
  it('renders just now under a minute', () => {
    expect(timeAgo(NOW, t, NOW)).toBe('just now');
    expect(timeAgo(new Date(NOW.getTime() + 30_000), t, NOW)).toBe('just now');
    expect(timeAgo(new Date(NOW.getTime() - 30_000), t, NOW)).toBe('just now');
  });

  it('renders minutes ago within ~10 minutes', () => {
    expect(timeAgo(new Date(NOW.getTime() - 60_000), t, NOW)).toBe('1m ago');
    expect(timeAgo(new Date(NOW.getTime() - 5 * 60_000), t, NOW)).toBe('5m ago');
    expect(timeAgo(new Date(NOW.getTime() - 10 * 60_000), t, NOW)).toBe('10m ago');
  });

  it('falls back to an absolute date at and beyond ~10 minutes', () => {
    const elevenMinutes = new Date(NOW.getTime() - 11 * 60_000);
    expect(timeAgo(elevenMinutes, t, NOW)).toBe(formatTimestamp(elevenMinutes, 'Date'));
    for (const ms of [HOUR_MS * 3, DAY_MS * 3]) {
      const old = new Date(NOW.getTime() - ms);
      expect(timeAgo(old, t, NOW)).toBe(formatTimestamp(old, 'Date'));
    }
    const old = new Date('2026-11-01T09:00:00Z');
    expect(timeAgo(old, t, NOW)).toBe(formatTimestamp(old, 'Date'));
  });

  it('does not render a distant future time as just now', () => {
    const future = new Date(NOW.getTime() + 5 * 60_000);
    expect(timeAgo(future, t, NOW)).toBe(formatTimestamp(future, 'Date'));
  });

  it('parses ISO strings and protobuf timestamps', () => {
    expect(timeAgo('2026-12-15T11:55:00Z', t, NOW)).toBe('5m ago');
    expect(timeAgo(secondsAgo(5 * 60_000), t, NOW)).toBe('5m ago');
  });

  it('returns an em dash for missing or unparseable input', () => {
    expect(timeAgo(undefined, t, NOW)).toBe('—');
    expect(timeAgo('not a date', t, NOW)).toBe('—');
  });
});
