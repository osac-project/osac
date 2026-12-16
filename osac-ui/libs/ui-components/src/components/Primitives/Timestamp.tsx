import { type ProtoTimestamp, toDate } from './protoTimestamp';

export type { ProtoTimestamp };

export type TimestampFormat = 'Full' | 'Date' | 'Time';

export interface TimestampProps {
  value?: ProtoTimestamp | string | Date | null;
  fallback?: string;
  format?: TimestampFormat;
}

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

const getTimestampValue = (date: Date, format?: TimestampFormat) => {
  switch (format) {
    case 'Date':
      return DATE_FORMAT.format(date);
    case 'Time':
      return TIME_FORMAT.format(date);
    default:
      return DISPLAY_FORMAT.format(date);
  }
};

export const Timestamp = ({ value, format, fallback = '—' }: TimestampProps) => {
  if (!value) {
    return <>{fallback}</>;
  }

  const date = toDate(value);
  if (!date) {
    return <>{fallback}</>;
  }

  return <time dateTime={date.toISOString()}>{getTimestampValue(date, format)}</time>;
};
