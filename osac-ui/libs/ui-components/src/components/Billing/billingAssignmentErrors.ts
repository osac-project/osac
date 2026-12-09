import type { TFunction } from 'i18next';

import type { SafeBillingError } from '../../api/v1/billing-errors';

const LOAD_UNAVAILABLE_REASONS = [
  'BILLING_NOT_CONFIGURED',
  'BILLING_PROVIDER_UNAVAILABLE',
  'UNAVAILABLE',
  'TIMEOUT',
];

export const billingLoadErrorExplanation = (error: SafeBillingError, t: TFunction): string => {
  if (error.kind === 'permission_denied') {
    return t('You do not have permission to view billing accounts.');
  }
  if (
    error.kind === 'unavailable' ||
    (error.reasonCode !== undefined && LOAD_UNAVAILABLE_REASONS.includes(error.reasonCode))
  ) {
    return assignmentErrorExplanation(error, t);
  }
  return t('Billing data could not be loaded. Try again later.');
};

export const assignmentErrorExplanation = (error: SafeBillingError, t: TFunction): string => {
  switch (error.reasonCode) {
    case 'BILLING_CORRELATION_ID_CONFLICT':
    case 'ACCOUNT_CORRELATION_CONFLICT':
      return t(
        'The External ID set in the billing provider differs from the one stored in this console; neither side was changed. The value in the provider must equal the one shown for this account; this console does not provide a way to clear it.',
      );
    case 'ACCOUNT_AMBIGUOUS':
    case 'AMBIGUOUS':
      return t(
        'More than one billing account in the billing provider carries this External ID, or the number found was unexpected, so the link could not be verified. Make sure the External ID is unique in the provider, then re-submit.',
      );
    case 'ACCOUNT_ALREADY_BOUND':
      return t(
        'This billing account is already linked to another tenant. The lists have been refreshed; choose a different account.',
      );
    case 'TENANT_ALREADY_BOUND':
      return t(
        'This tenant already has a billing account. The list has been refreshed; use Reassign from the current assignment.',
      );
    case 'ACCOUNT_INACTIVE':
      return t(
        'This billing account is no longer active. The lists have been refreshed. Choose an active account.',
      );
    case 'ACCOUNT_STATE_UNKNOWN':
      return t(
        'The billing account state is not currently known. The lists have been refreshed; choose an active account.',
      );
    case 'BILLING_OPERATION_RETRY':
      return t(
        'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
      );
    case 'BILLING_PROVIDER_UNAVAILABLE':
    case 'UNAVAILABLE':
    case 'TIMEOUT':
      return t('The billing provider is unavailable. Try again later.');
    case 'UNAUTHORIZED':
      return t(
        'The billing provider could not authorize this request. Contact your administrator.',
      );
    case 'BILLING_NOT_CONFIGURED':
      return t('Billing is not configured for this deployment.');
    case 'BILLING_CURRENCY_MISMATCH':
      return t('The billing account currency does not match the tenant billing configuration.');
    case 'BILLING_PROVIDER_CORRELATION_WRITE_UNSUPPORTED':
      return t(
        'The assignment needs provider-side verification. Follow the pending remediation on the Billing page.',
      );
    default:
      break;
  }

  if (error.kind === 'permission_denied') {
    return t('You do not have permission to change billing assignments.');
  }
  if (error.kind === 'unavailable') {
    return t('The billing provider is unavailable. Try again later.');
  }
  if (error.kind === 'validation') {
    return t('Review the tenant and billing account selection, then try again.');
  }
  if (error.kind === 'conflict') {
    return t(
      'The assignment changed while you were working. The lists have been refreshed; review the current assignment and try again.',
    );
  }
  return t('Billing assignment could not be saved. Try again later.');
};
