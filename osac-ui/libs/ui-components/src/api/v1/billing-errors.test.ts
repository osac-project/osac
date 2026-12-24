import { Code, ConnectError } from '@connectrpc/connect';
import { describe, expect, it } from 'vitest';

import { mapBillingConnectError } from './billing-errors';

const ALLOWLISTED_REASONS = [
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
];

const encodeStringField = (fieldNumber: number, value: string): number[] => {
  const bytes = [...new TextEncoder().encode(value)];
  return [(fieldNumber << 3) | 2, bytes.length, ...bytes];
};

const errorInfoDetail = (reason: string, domain = 'osac') => ({
  type: 'google.rpc.ErrorInfo',
  value: new Uint8Array([...encodeStringField(1, reason), ...encodeStringField(2, domain)]),
});

const errorWithDetails = (code: Code, details: unknown[]) => {
  const error = new ConnectError('private provider response body', code, {
    authorization: 'Bearer private-token',
  });
  error.details = details as typeof error.details;
  return error;
};

describe('mapBillingConnectError', () => {
  it.each(ALLOWLISTED_REASONS)('returns allowlisted ErrorInfo reason %s', (reason) => {
    expect(
      mapBillingConnectError(errorWithDetails(Code.FailedPrecondition, [errorInfoDetail(reason)])),
    ).toEqual({ reasonCode: reason, kind: 'conflict' });
  });

  it.each([
    'BILLING_UNKNOWN_THING',
    'billing_not_configured',
    'BILLING_NOT_CONFIGURED ',
    'ACCOUNT_ID_7f3a9c21',
    'https://billing.example.test/accounts/7f3a9c21',
    'Bearer eyJhbGciOiJIUzI1NiJ9',
    'external billing id 4242 is already in use',
    '',
  ])('rejects non-allowlisted ErrorInfo reason %j', (reason) => {
    expect(
      mapBillingConnectError(
        errorWithDetails(Code.FailedPrecondition, [
          errorInfoDetail(reason, 'private provider data'),
        ]),
      ),
    ).toEqual({ kind: 'conflict' });
  });

  it('returns only the allowlisted reason and never the message or detail text', () => {
    const result = mapBillingConnectError(
      errorWithDetails(Code.FailedPrecondition, [
        errorInfoDetail('BILLING_CORRELATION_ID_CONFLICT', 'private provider data'),
      ]),
    );

    expect(result).toEqual({
      reasonCode: 'BILLING_CORRELATION_ID_CONFLICT',
      kind: 'conflict',
    });
    expect(JSON.stringify(result)).not.toContain('private');
    expect(JSON.stringify(result)).not.toContain('Bearer');
  });

  it('skips unknown reasons and returns the first allowlisted ErrorInfo reason', () => {
    expect(
      mapBillingConnectError(
        errorWithDetails(Code.FailedPrecondition, [
          errorInfoDetail('ACCOUNT_ID_7f3a9c21'),
          errorInfoDetail('ACCOUNT_INACTIVE'),
        ]),
      ),
    ).toEqual({ reasonCode: 'ACCOUNT_INACTIVE', kind: 'conflict' });
  });

  it('ignores allowlisted values carried by a non-ErrorInfo detail', () => {
    const retryInfo = { ...errorInfoDetail('ACCOUNT_INACTIVE'), type: 'google.rpc.RetryInfo' };

    expect(mapBillingConnectError(errorWithDetails(Code.Unavailable, [retryInfo]))).toEqual({
      kind: 'unavailable',
    });
  });

  it('does not treat raw message text as a reason source', () => {
    expect(
      mapBillingConnectError(new ConnectError('ACCOUNT_ALREADY_BOUND', Code.FailedPrecondition)),
    ).toEqual({ kind: 'conflict' });
    expect(
      mapBillingConnectError(
        new ConnectError(
          'billing provider error: TIMEOUT, provider response must stay private',
          Code.Unavailable,
        ),
      ),
    ).toEqual({ kind: 'unavailable' });
  });

  it.each([
    [Code.FailedPrecondition, 'conflict'],
    [Code.AlreadyExists, 'conflict'],
    [Code.Aborted, 'conflict'],
    [Code.PermissionDenied, 'permission_denied'],
    [Code.Unavailable, 'unavailable'],
    [Code.DeadlineExceeded, 'unavailable'],
    [Code.InvalidArgument, 'validation'],
    [Code.OutOfRange, 'validation'],
    [Code.Internal, 'unknown'],
    [Code.Unimplemented, 'unimplemented'],
  ] as const)('maps Connect code %s to %s', (code, kind) => {
    expect(mapBillingConnectError(new ConnectError('private body', code))).toEqual({ kind });
  });

  it('maps a non-Connect error to unknown without a reason', () => {
    expect(mapBillingConnectError(new Error('BILLING_CORRELATION_ID_CONFLICT'))).toEqual({
      kind: 'unknown',
    });
  });
});
