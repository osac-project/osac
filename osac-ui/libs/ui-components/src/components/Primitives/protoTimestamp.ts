import type { Timestamp } from '@bufbuild/protobuf/wkt';

/**
 * Shared reader for the protobuf Timestamp shape the UI receives.
 *
 * `seconds` and `nanos` are always set: the generated google.protobuf.Timestamp
 * type declares both required. Used by Timestamp.tsx (absolute rendering).
 */
export type ProtoTimestamp = Timestamp;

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
