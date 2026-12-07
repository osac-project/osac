import { Code, ConnectError } from '@connectrpc/connect';

export type BillingErrorKind =
  | 'conflict'
  | 'permission_denied'
  | 'unavailable'
  | 'unimplemented'
  | 'validation'
  | 'unknown';

/**
 * Reasons the billing servers attach as google.rpc.ErrorInfo.reason, from
 * fulfillment-service/internal/servers/billing_guard.go, private_billing_accounts_server.go,
 * private_tenant_billing_assignments_server.go and fulfillment-service/internal/billing/.
 * Unlisted values are never returned.
 */
const BILLING_REASON_CODES = [
  'BILLING_NOT_CONFIGURED',
  'BILLING_PROVIDER_UNAVAILABLE',
  'BILLING_OPERATION_RETRY',
  'BILLING_CORRELATION_ID_CONFLICT',
  'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED',
  'BILLING_CURRENCY_MISMATCH',
  'ACCOUNT_ALREADY_BOUND',
  'TENANT_ALREADY_BOUND',
  'ACCOUNT_INACTIVE',
  'ACCOUNT_STATE_UNKNOWN',
  'ACCOUNT_AMBIGUOUS',
  'ACCOUNT_CORRELATION_CONFLICT',
  'NOT_CONFIGURED',
  'UNAVAILABLE',
  'TIMEOUT',
  'UNAUTHORIZED',
  'MALFORMED',
  'CONFLICT',
  'UNSUPPORTED',
  'AMBIGUOUS',
  'NOT_FOUND',
  'BILLING_ACCOUNT_UNAVAILABLE',
] as const;

export type BillingReasonCode = (typeof BILLING_REASON_CODES)[number];

export interface SafeBillingError {
  reasonCode?: BillingReasonCode;
  kind: BillingErrorKind;
}

const ERROR_INFO_TYPE = 'google.rpc.ErrorInfo';
const ERROR_INFO_REASON_FIELD = 1;

const isBillingReasonCode = (value: string): value is BillingReasonCode =>
  (BILLING_REASON_CODES as readonly string[]).includes(value);

const readVarint = (
  bytes: Uint8Array,
  offset: number,
): { value: number; nextOffset: number } | undefined => {
  let value = 0;
  let shift = 0;
  for (let index = offset; index < bytes.length && shift < 35; index += 1) {
    const byte = bytes[index];
    value |= (byte & 0x7f) << shift;
    if ((byte & 0x80) === 0) {
      return { value: value >>> 0, nextOffset: index + 1 };
    }
    shift += 7;
  }
  return undefined;
};

const errorInfoReason = (bytes: Uint8Array): string | undefined => {
  let offset = 0;
  while (offset < bytes.length) {
    const tag = readVarint(bytes, offset);
    if (!tag || tag.value === 0) {
      return undefined;
    }
    offset = tag.nextOffset;
    const fieldNumber = tag.value >>> 3;
    const wireType = tag.value & 0x07;

    if (wireType === 2) {
      const length = readVarint(bytes, offset);
      if (!length || length.value > bytes.length - length.nextOffset) {
        return undefined;
      }
      const endOffset = length.nextOffset + length.value;
      if (fieldNumber === ERROR_INFO_REASON_FIELD) {
        return new TextDecoder().decode(bytes.subarray(length.nextOffset, endOffset));
      }
      offset = endOffset;
    } else if (wireType === 0) {
      const value = readVarint(bytes, offset);
      if (!value) {
        return undefined;
      }
      offset = value.nextOffset;
    } else if (wireType === 1) {
      offset += 8;
    } else if (wireType === 5) {
      offset += 4;
    } else {
      return undefined;
    }

    if (offset > bytes.length) {
      return undefined;
    }
  }
  return undefined;
};

const reasonCodeFromDetails = (error: ConnectError): BillingReasonCode | undefined => {
  for (const detail of error.details) {
    if (!('type' in detail) || detail.type !== ERROR_INFO_TYPE) {
      continue;
    }
    const reason = errorInfoReason(detail.value);
    if (reason !== undefined && isBillingReasonCode(reason)) {
      return reason;
    }
  }
  return undefined;
};

const errorKind = (code: Code): BillingErrorKind => {
  if ([Code.FailedPrecondition, Code.AlreadyExists, Code.Aborted].includes(code)) {
    return 'conflict';
  }
  if (code === Code.PermissionDenied) {
    return 'permission_denied';
  }
  if ([Code.Unavailable, Code.DeadlineExceeded].includes(code)) {
    return 'unavailable';
  }
  if (code === Code.Unimplemented) {
    return 'unimplemented';
  }
  if ([Code.InvalidArgument, Code.OutOfRange].includes(code)) {
    return 'validation';
  }
  return 'unknown';
};

export const mapBillingConnectError = (error: unknown): SafeBillingError => {
  if (!(error instanceof ConnectError)) {
    return { kind: 'unknown' };
  }

  const kind = errorKind(error.code);
  const reasonCode = reasonCodeFromDetails(error);
  return reasonCode ? { reasonCode, kind } : { kind };
};
