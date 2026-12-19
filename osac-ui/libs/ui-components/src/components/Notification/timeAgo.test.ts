import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { timeAgo } from './timeAgo';

const NOW = new Date('2026-12-15T12:00:00Z');
const secondsAgo = (ms: number) => ({
  seconds: BigInt(Math.floor((NOW.getTime() - ms) / 1000)),
  nanos: 0,
});

const t: TFunction = ((key: string, options?: { count?: number }) =>
  key.replace('{{count}}', String(options?.count ?? ''))) as never;

describe('timeAgo', () => {
  it('renders minutes ago for sub-hour ages', () => {
    expect(timeAgo(new Date(NOW.getTime() - 5 * 60_000), NOW, t)).toBe('5m ago');
    expect(timeAgo(new Date(NOW.getTime() - 59 * 60_000), NOW, t)).toBe('59m ago');
  });

  it('renders hours ago for sub-day ages', () => {
    expect(timeAgo(new Date(NOW.getTime() - 3 * 3_600_000), NOW, t)).toBe('3h ago');
    expect(timeAgo(new Date(NOW.getTime() - 23 * 3_600_000), NOW, t)).toBe('23h ago');
  });

  it('renders days ago for ages up to seven days', () => {
    expect(timeAgo(new Date(NOW.getTime() - 2 * 86_400_000), NOW, t)).toBe('2d ago');
    expect(timeAgo(new Date(NOW.getTime() - 6 * 86_400_000), NOW, t)).toBe('6d ago');
    expect(timeAgo(new Date(NOW.getTime() - 7 * 86_400_000), NOW, t)).toBe('7d ago');
  });

  it('falls back to an absolute date beyond 7 days', () => {
    const old = new Date('2026-11-01T09:00:00Z');
    expect(timeAgo(old, NOW, t)).toBe('Nov 1, 2026');
    expect(timeAgo(new Date(NOW.getTime() - 7 * 86_400_000 - 1), NOW, t)).toBe('Dec 8, 2026');
  });

  it('renders just now for the present and clock-skew future times', () => {
    expect(timeAgo(NOW, NOW, t)).toBe('just now');
    expect(timeAgo(new Date(NOW.getTime() + 30_000), NOW, t)).toBe('just now');
  });

  it('does not render a distant future time as just now', () => {
    expect(timeAgo(new Date(NOW.getTime() + 5 * 60_000), NOW, t)).toBe('Dec 15, 2026');
  });

  it('uses the right unit at exact boundaries', () => {
    expect(timeAgo(new Date(NOW.getTime() - 60_000), NOW, t)).toBe('1m ago');
    expect(timeAgo(new Date(NOW.getTime() - 60 * 60_000), NOW, t)).toBe('1h ago');
    expect(timeAgo(new Date(NOW.getTime() - 24 * 60 * 60_000), NOW, t)).toBe('1d ago');
  });

  it('parses ISO strings and protobuf timestamps', () => {
    expect(timeAgo('2026-12-15T10:30:00Z', NOW, t)).toBe('1h ago');
    expect(timeAgo(secondsAgo(5 * 60_000), NOW, t)).toBe('5m ago');
  });

  it('returns an em dash for missing or unparseable input', () => {
    expect(timeAgo(undefined, NOW, t)).toBe('—');
    expect(timeAgo('not a date', NOW, t)).toBe('—');
  });
});
