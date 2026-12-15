import type { TFunction } from 'i18next';

import { type ProtoTimestamp, toDate } from '../Primitives/protoTimestamp';

export type TimeAgoInput = string | Date | undefined | ProtoTimestamp;

const MINUTE_MS = 60_000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;
const MAX_RELATIVE_MS = 7 * DAY_MS;

const ABSOLUTE_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  year: 'numeric',
});

/**
 * Relative age of a timestamp: `Xm ago` / `Xh ago` / `Xd ago`, an absolute
 * short date beyond 7 days, `just now` for the present and near future.
 * All user-visible strings go through t(). Returns `—` when the input
 * cannot be parsed.
 */
export const timeAgo = (value: TimeAgoInput, now: Date = new Date(), t: TFunction): string => {
  const date = toDate(value);
  if (!date) {
    return '—';
  }

  const diff = now.getTime() - date.getTime();
  if (diff < MINUTE_MS) {
    // Covers both "just now" and mildly future timestamps from clock skew.
    return t('just now');
  }
  if (diff < HOUR_MS) {
    return t('{{count}}m ago', { count: Math.floor(diff / MINUTE_MS) });
  }
  if (diff < DAY_MS) {
    return t('{{count}}h ago', { count: Math.floor(diff / HOUR_MS) });
  }
  if (diff < MAX_RELATIVE_MS) {
    return t('{{count}}d ago', { count: Math.floor(diff / DAY_MS) });
  }
  return ABSOLUTE_FORMAT.format(date);
};
