export type ProtoTimestamp = {
  seconds?: bigint;
  nanos?: number;
};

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

const isProtoTimestamp = (value: unknown): value is ProtoTimestamp => {
  if (!value || typeof value !== 'object') {
    return false;
  }
  return 'seconds' in value && typeof value.seconds === 'bigint';
};

const toDate = (value: TimeAgoInput): Date | undefined => {
  if (value === undefined) {
    return undefined;
  }
  if (value instanceof Date) {
    return Number.isNaN(value.getTime()) ? undefined : value;
  }
  if (typeof value === 'string') {
    const trimmed = value.trim();
    if (!trimmed) {
      return undefined;
    }
    const parsed = Date.parse(trimmed);
    return Number.isNaN(parsed) ? undefined : new Date(parsed);
  }
  if (isProtoTimestamp(value)) {
    if (value.seconds === undefined) {
      return undefined;
    }
    const ms = Number(value.seconds) * 1000 + Math.floor((value.nanos ?? 0) / 1_000_000);
    const date = new Date(ms);
    return Number.isNaN(date.getTime()) ? undefined : date;
  }
  return undefined;
};

/**
 * Relative age of a timestamp: `Xm ago` / `Xh ago` / `Xd ago`, an absolute
 * short date beyond 7 days, `just now` for the present and near future.
 * Returns `—` when the input cannot be parsed.
 */
export const timeAgo = (value: TimeAgoInput, now: Date = new Date()): string => {
  const date = toDate(value);
  if (!date) {
    return '—';
  }

  const diff = now.getTime() - date.getTime();
  if (diff < MINUTE_MS) {
    // Covers both "just now" and mildly future timestamps from clock skew.
    return 'just now';
  }
  if (diff < HOUR_MS) {
    return `${Math.floor(diff / MINUTE_MS)}m ago`;
  }
  if (diff < DAY_MS) {
    return `${Math.floor(diff / HOUR_MS)}h ago`;
  }
  if (diff < MAX_RELATIVE_MS) {
    return `${Math.floor(diff / DAY_MS)}d ago`;
  }
  return ABSOLUTE_FORMAT.format(date);
};
