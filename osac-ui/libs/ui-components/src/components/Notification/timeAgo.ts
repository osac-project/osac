import type { TFunction } from 'i18next';

import { formatTimestamp } from '../Primitives/dateFormat';
import { type ProtoTimestamp, toDate } from '../Primitives/protoTimestamp';

type TimeAgoInput = string | Date | undefined | ProtoTimestamp;

const MINUTE_MS = 60_000;
const HOUR_MS = 60 * MINUTE_MS;
const DAY_MS = 24 * HOUR_MS;
const MAX_RELATIVE_MS = 7 * DAY_MS;
const MAX_CLOCK_SKEW_MS = MINUTE_MS;

/**
 * Relative age of a timestamp: `Xm ago` / `Xh ago` / `Xd ago`, an absolute
 * short date beyond 7 days, `just now` for the present and small clock skew.
 * Relative labels go through t(); the absolute-date fallback and the em dash
 * for unparseable input are locale glyphs, not catalog strings.
 */
export const timeAgo = (value: TimeAgoInput, t: TFunction, now: Date = new Date()): string => {
  const date = toDate(value);
  if (!date) {
    return '—';
  }

  const diff = now.getTime() - date.getTime();
  if (diff < 0) {
    if (diff >= -MAX_CLOCK_SKEW_MS) {
      return t('just now');
    }
    return formatTimestamp(date, 'Date');
  }
  if (diff < MINUTE_MS) {
    return t('just now');
  }
  if (diff < HOUR_MS) {
    return t('{{count}}m ago', { count: Math.floor(diff / MINUTE_MS) });
  }
  if (diff < DAY_MS) {
    return t('{{count}}h ago', { count: Math.floor(diff / HOUR_MS) });
  }
  if (diff <= MAX_RELATIVE_MS) {
    return t('{{count}}d ago', { count: Math.floor(diff / DAY_MS) });
  }
  return formatTimestamp(date, 'Date');
};
