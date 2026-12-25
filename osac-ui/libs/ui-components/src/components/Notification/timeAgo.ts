import type { TFunction } from 'i18next';

import { formatTimestamp } from '../Primitives/dateFormat';
import { type ProtoTimestamp, toDate } from '../Primitives/protoTimestamp';

type TimeAgoInput = string | Date | undefined | ProtoTimestamp;

const MINUTE_MS = 60_000;
const RELATIVE_LIMIT_MS = 10.5 * MINUTE_MS; // console convention: relative only within ~10 minutes
const MAX_CLOCK_SKEW_MS = MINUTE_MS;

/**
 * Relative age of a timestamp: `just now` under a minute, `Xm ago` within
 * ~10 minutes, an absolute short date beyond that, `—` for missing input.
 * Matches the console convention for timestamps.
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
  if (diff < RELATIVE_LIMIT_MS) {
    return t('{{count}}m ago', { count: Math.floor(diff / MINUTE_MS) });
  }
  return formatTimestamp(date, 'Date');
};
