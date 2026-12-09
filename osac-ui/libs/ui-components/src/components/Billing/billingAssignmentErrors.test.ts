import type { TFunction } from 'i18next';
import { describe, expect, it } from 'vitest';

import { assignmentErrorExplanation, billingLoadErrorExplanation } from './billingAssignmentErrors';
import type { BillingReasonCode, SafeBillingError } from '../../api/v1/billing-errors';

const t = ((key: string) => key) as TFunction;

const CONFLICT_COPY =
  'The External ID set in the billing provider differs from the one stored in this console; neither side was changed. The value in the provider must equal the one shown for this account; this console does not provide a way to clear it.';
const AMBIGUOUS_COPY =
  'More than one billing account in the billing provider carries this External ID, or the number found was unexpected, so the link could not be verified. Make sure the External ID is unique in the provider, then re-submit.';
const GENERIC_COPY = 'Billing assignment could not be saved. Try again later.';

const explicitCopy: Array<[BillingReasonCode, string]> = [
  ['BILLING_CORRELATION_ID_CONFLICT', CONFLICT_COPY],
  ['ACCOUNT_CORRELATION_CONFLICT', CONFLICT_COPY],
  ['ACCOUNT_AMBIGUOUS', AMBIGUOUS_COPY],
  ['AMBIGUOUS', AMBIGUOUS_COPY],
  [
    'ACCOUNT_ALREADY_BOUND',
    'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
  ],
  [
    'TENANT_ALREADY_BOUND',
    'This tenant already has a billing account. The list has been refreshed; use Reassign from the current assignment.',
  ],
  [
    'ACCOUNT_INACTIVE',
    'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
  ],
  [
    'ACCOUNT_STATE_UNKNOWN',
    'The billing account state is not currently known. The lists have been refreshed; choose an active account.',
  ],
  [
    'BILLING_OPERATION_RETRY',
    'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
  ],
  ['BILLING_PROVIDER_UNAVAILABLE', 'The billing provider is unavailable. Try again later.'],
  ['UNAVAILABLE', 'The billing provider is unavailable. Try again later.'],
  ['TIMEOUT', 'The billing provider is unavailable. Try again later.'],
  [
    'UNAUTHORIZED',
    'The billing provider could not authorize this request. Contact your administrator.',
  ],
  ['BILLING_NOT_CONFIGURED', 'Billing is not configured for this deployment.'],
  [
    'BILLING_CURRENCY_MISMATCH',
    'The billing account currency does not match the tenant billing configuration.',
  ],
  [
    'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED',
    'The assignment needs provider-side verification. Follow the pending remediation on the Billing page.',
  ],
];

const unmappedReasons: BillingReasonCode[] = [
  'NOT_CONFIGURED',
  'MALFORMED',
  'CONFLICT',
  'UNSUPPORTED',
  'NOT_FOUND',
];

describe('assignmentErrorExplanation', () => {
  it.each(explicitCopy)('maps %s to its fixed explanation', (reasonCode, copy) => {
    expect(assignmentErrorExplanation({ kind: 'unknown', reasonCode }, t)).toBe(copy);
  });

  it('keeps External ID conflicts and ambiguity on distinct copy', () => {
    expect(
      assignmentErrorExplanation({ kind: 'conflict', reasonCode: 'ACCOUNT_AMBIGUOUS' }, t),
    ).toBe(AMBIGUOUS_COPY);
    expect(assignmentErrorExplanation({ kind: 'conflict', reasonCode: 'AMBIGUOUS' }, t)).toBe(
      AMBIGUOUS_COPY,
    );
    expect(AMBIGUOUS_COPY).not.toBe(CONFLICT_COPY);
  });

  it.each(unmappedReasons)(
    'uses the generic explanation without showing the %s code',
    (reasonCode) => {
      const copy = assignmentErrorExplanation({ kind: 'unknown', reasonCode }, t);
      expect(copy).toBe(GENERIC_COPY);
      expect(copy).not.toContain(reasonCode);
    },
  );

  it('never echoes a reason code or provider value in any explanation', () => {
    const reasons = [...explicitCopy.map(([reason]) => reason), ...unmappedReasons];
    for (const reasonCode of reasons) {
      const copy = assignmentErrorExplanation({ kind: 'unknown', reasonCode }, t);
      expect(copy).not.toContain(reasonCode);
      expect(copy).not.toMatch(/ext-id|token|raw/i);
    }
  });

  it.each<[SafeBillingError['kind'], string]>([
    ['permission_denied', 'You do not have permission to change billing assignments.'],
    ['unavailable', 'The billing provider is unavailable. Try again later.'],
    ['validation', 'Review the tenant and billing account selection, then try again.'],
    [
      'conflict',
      'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
    ],
    ['unknown', GENERIC_COPY],
  ])('falls back to %s copy when no reason code is present', (kind, copy) => {
    expect(assignmentErrorExplanation({ kind }, t)).toBe(copy);
  });
});

describe('billingLoadErrorExplanation', () => {
  it.each<[string, SafeBillingError, string]>([
    [
      'permission denied',
      { kind: 'permission_denied' },
      'You do not have permission to view billing accounts.',
    ],
    [
      'an unavailable provider',
      { kind: 'unavailable' },
      'The billing provider is unavailable. Try again later.',
    ],
    [
      'a provider timeout reason',
      { kind: 'unknown', reasonCode: 'TIMEOUT' },
      'The billing provider is unavailable. Try again later.',
    ],
    [
      'billing not configured',
      { kind: 'unknown', reasonCode: 'BILLING_NOT_CONFIGURED' },
      'Billing is not configured for this deployment.',
    ],
    [
      'any other failure',
      { kind: 'unknown' },
      'Billing data could not be loaded. Try again later.',
    ],
  ])('explains %s without a reason code or raw text', (_label, error, expected) => {
    expect(billingLoadErrorExplanation(error, t)).toBe(expected);
  });
});
