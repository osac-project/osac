import type { Timestamp as ProtobufTimestamp } from '@bufbuild/protobuf/wkt';

export type ProtoTimestamp = ProtobufTimestamp;

export type TimestampFormat = 'Full' | 'Date' | 'Time';

const DISPLAY_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'numeric',
  day: 'numeric',
  year: 'numeric',
  hour: '2-digit',
  minute: '2-digit',
  hour12: false,
});

const DATE_FORMAT = new Intl.DateTimeFormat('en-US', {
  month: 'short',
  day: 'numeric',
  year: 'numeric',
});

const TIME_FORMAT = new Intl.DateTimeFormat('en-US', {
  hour: 'numeric',
  minute: '2-digit',
  second: '2-digit',
  hour12: true,
});

export const toDate = (value: ProtoTimestamp | string | Date | undefined): Date | undefined => {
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
  const ms = Number(value.seconds) * 1000 + Math.floor(value.nanos / 1_000_000);
  const date = new Date(ms);
  return Number.isNaN(date.getTime()) ? undefined : date;
};

/** Formats a date with the same formats used by the Timestamp component. */
export const formatTimestamp = (date: Date, format: TimestampFormat = 'Full'): string => {
  switch (format) {
    case 'Date':
      return DATE_FORMAT.format(date);
    case 'Time':
      return TIME_FORMAT.format(date);
    default:
      return DISPLAY_FORMAT.format(date);
  }
};

export interface TimestampProps {
  value?: ProtoTimestamp | string | Date | null;
  fallback?: string;
  format?: TimestampFormat;
}

export const Timestamp = ({ value, format, fallback = '—' }: TimestampProps) => {
  if (!value) {
    return <>{fallback}</>;
  }

  const date = toDate(value);
  if (!date) {
    return <>{fallback}</>;
  }

  return <time dateTime={date.toISOString()}>{formatTimestamp(date, format)}</time>;
};
