import { type TimestampFormat, formatTimestamp } from './dateFormat';
import { type ProtoTimestamp, toDate } from './protoTimestamp';

export type { ProtoTimestamp, TimestampFormat };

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
