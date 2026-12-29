import type { Timestamp as ProtobufTimestamp } from '@bufbuild/protobuf/wkt';

import { type TimestampFormat, formatTimestamp } from './dateFormat';

export type ProtoTimestamp = ProtobufTimestamp;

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
