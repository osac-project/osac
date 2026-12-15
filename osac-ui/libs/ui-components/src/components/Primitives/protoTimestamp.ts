/**
 * Shared reader for the protobuf Timestamp shape the UI receives.
 *
 * Protobuf-es emits `{ seconds: bigint; nanos?: number }` for google.protobuf.Timestamp.
 * Used by Timestamp.tsx (absolute rendering) and timeAgo.ts (relative rendering).
 */

export type ProtoTimestamp = {
  seconds?: bigint;
  nanos?: number;
};

export const isProtoTimestamp = (value: unknown): value is ProtoTimestamp => {
  if (!value || typeof value !== 'object') {
    return false;
  }
  return 'seconds' in value && 'nanos' in value;
};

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
