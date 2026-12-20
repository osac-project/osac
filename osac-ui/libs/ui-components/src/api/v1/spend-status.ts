// The spend status read is a REST GET without a generated Connect descriptor,
// so the generic resource hooks (which require one) cannot serve it.
// eslint-disable-next-line no-restricted-imports
import { useQuery } from '@tanstack/react-query';
import type { TFunction } from 'i18next';

import { UnauthorizedError, unauthenticatedEvent } from '../../utils/unauthorizedError';

/**
 * Scope a spend status covers. The server serves tenant scope only; project
 * scope is rejected until project funding exists.
 */
export type SpendStatusScope =
  | 'SPEND_STATUS_SCOPE_UNSPECIFIED'
  | 'SPEND_STATUS_SCOPE_TENANT'
  | 'SPEND_STATUS_SCOPE_PROJECT';

/** How the tenant's spending is funded. */
export type SpendFundingMode =
  | 'SPEND_FUNDING_MODE_UNSPECIFIED'
  | 'SPEND_FUNDING_MODE_PREPAID_WALLET'
  | 'SPEND_FUNDING_MODE_POSTPAID_BUDGET';

/** Provider-reported state of the tenant's funds. */
export type SpendState =
  | 'SPEND_STATE_UNSPECIFIED'
  | 'SPEND_STATE_FUNDED'
  | 'SPEND_STATE_LOW'
  | 'SPEND_STATE_DEPLETED'
  | 'SPEND_STATE_UNKNOWN';

/** Why a status is `SPEND_STATE_UNKNOWN`. Set only for that state. */
export type SpendUnknownReason =
  | 'SPEND_UNKNOWN_REASON_UNSPECIFIED'
  | 'SPEND_UNKNOWN_REASON_NOT_CONFIGURED'
  | 'SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT'
  | 'SPEND_UNKNOWN_REASON_UNSUPPORTED'
  | 'SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE'
  | 'SPEND_UNKNOWN_REASON_PROVIDER_REPORTED';

/** Whether OSAC would allow this tenant's next order, derived from the state. */
export type SpendProvisioningEligibility =
  | 'SPEND_PROVISIONING_ELIGIBILITY_UNSPECIFIED'
  | 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE'
  | 'SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE'
  | 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN';

/** Whether a value came from the provider or was derived by OSAC. */
export type SpendValueSource =
  | 'SPEND_VALUE_SOURCE_UNSPECIFIED'
  | 'SPEND_VALUE_SOURCE_PROVIDER'
  | 'SPEND_VALUE_SOURCE_DERIVED';

/** An amount of money as the provider reported it; nothing is defaulted. */
export interface SpendAmount {
  amount?: string;
  currency?: string;
}

/**
 * The public spend status of one tenant, in the snake_case JSON the public
 * REST route emits (`UseProtoNames`). Fields are optional because protojson
 * omits unset values; an absent field means the server did not report it.
 */
export interface SpendStatus {
  scope?: SpendStatusScope;
  tenant?: string;
  funding_mode?: SpendFundingMode;
  balance?: SpendAmount;
  ceiling?: SpendAmount;
  remaining_percentage?: string;
  remaining_percentage_source?: SpendValueSource;
  state?: SpendState;
  unknown_reason?: SpendUnknownReason;
  provisioning_eligibility?: SpendProvisioningEligibility;
  /** RFC 3339 timestamp of the provider read. */
  retrieved_at?: string;
  /** protobuf Duration text of the answer's age, such as `1.234s`. */
  staleness?: string;
}

/** The public REST route for one tenant's spend status. */
export const SPEND_STATUS_PATH = '/api/fulfillment/v1/spend_status';

export const spendStatusPath = (tenant: string): string =>
  `${SPEND_STATUS_PATH}/${encodeURIComponent(tenant)}`;

export const spendStatusQueryKey = (tenant: string): readonly string[] => ['spend-status', tenant];

/** A spend-status read failed; the message is safe to show. */
export class SpendStatusError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'SpendStatusError';
  }
}

const SPEND_STATES: readonly SpendState[] = [
  'SPEND_STATE_FUNDED',
  'SPEND_STATE_LOW',
  'SPEND_STATE_DEPLETED',
  'SPEND_STATE_UNKNOWN',
];

const SPEND_VALUE_SOURCES: readonly SpendValueSource[] = [
  'SPEND_VALUE_SOURCE_UNSPECIFIED',
  'SPEND_VALUE_SOURCE_PROVIDER',
  'SPEND_VALUE_SOURCE_DERIVED',
];

const isRecord = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === 'object';

const isSpendState = (value: unknown): value is SpendState =>
  typeof value === 'string' && (SPEND_STATES as readonly string[]).includes(value);

const isSpendValueSource = (value: unknown): value is SpendValueSource =>
  typeof value === 'string' && (SPEND_VALUE_SOURCES as readonly string[]).includes(value);

const isSpendAmount = (value: unknown): value is SpendAmount =>
  isRecord(value) &&
  (value.amount === undefined || typeof value.amount === 'string') &&
  (value.currency === undefined || typeof value.currency === 'string');

const parseSpendAmount = (value: unknown): SpendAmount | undefined => {
  if (value === undefined) {
    return undefined;
  }
  if (!isSpendAmount(value)) {
    throw new SpendStatusError('The spend status response contains a malformed amount.');
  }
  return { amount: value.amount, currency: value.currency };
};

/**
 * Validates a public spend status JSON body. Throws instead of defaulting
 * when the body is not the documented shape, so a malformed answer never
 * renders as funded or as zero.
 */
export const parseSpendStatus = (body: unknown): SpendStatus => {
  if (!isRecord(body)) {
    throw new SpendStatusError('The spend status response is not an object.');
  }
  if (typeof body.tenant !== 'string' || body.tenant.trim() === '') {
    throw new SpendStatusError('The spend status response has no tenant.');
  }
  if (!isSpendState(body.state)) {
    throw new SpendStatusError('The spend status response has an unknown state.');
  }
  if (
    body.remaining_percentage_source !== undefined &&
    !isSpendValueSource(body.remaining_percentage_source)
  ) {
    throw new SpendStatusError('The spend status response has an unknown percentage source.');
  }

  return {
    scope: body.scope as SpendStatusScope | undefined,
    tenant: body.tenant,
    funding_mode: body.funding_mode as SpendFundingMode | undefined,
    balance: parseSpendAmount(body.balance),
    ceiling: parseSpendAmount(body.ceiling),
    remaining_percentage:
      typeof body.remaining_percentage === 'string' ? body.remaining_percentage : undefined,
    remaining_percentage_source: body.remaining_percentage_source,
    state: body.state,
    unknown_reason: body.unknown_reason as SpendUnknownReason | undefined,
    provisioning_eligibility: body.provisioning_eligibility as
      | SpendProvisioningEligibility
      | undefined,
    retrieved_at: typeof body.retrieved_at === 'string' ? body.retrieved_at : undefined,
    staleness: typeof body.staleness === 'string' ? body.staleness : undefined,
  };
};

export interface FetchSpendStatusOptions {
  signal?: AbortSignal;
}

/**
 * Reads one tenant's spend status from the public REST route. The route is
 * tenant-scoped and authorized in fulfillment-service; this function adds no
 * client-side filtering or defaults.
 */
export const fetchSpendStatus = async (
  tenant: string,
  options: FetchSpendStatusOptions = {},
): Promise<SpendStatus> => {
  if (tenant.trim() === '') {
    throw new SpendStatusError('A tenant is required to read the spend status.');
  }

  const response = await fetch(spendStatusPath(tenant), {
    method: 'GET',
    headers: { Accept: 'application/json' },
    credentials: 'same-origin',
    signal: options.signal,
  });

  if (response.status === 401) {
    // Mirror the Connect interceptor in api-context.tsx: an expired session
    // must start the login flow rather than showing a dead unauthorized page.
    window.dispatchEvent(new Event(unauthenticatedEvent));
    throw new UnauthorizedError();
  }
  if (!response.ok) {
    throw new SpendStatusError(`The spend status request failed with HTTP ${response.status}.`);
  }

  const status = parseSpendStatus((await response.json()) as unknown);
  if (status.tenant !== tenant) {
    throw new SpendStatusError('The spend status response belongs to a different tenant.');
  }
  return status;
};

/** Reads one tenant's spend status; disabled while no tenant is selected. */
export const useSpendStatus = (tenant: string | undefined) =>
  useQuery({
    queryKey: spendStatusQueryKey(tenant ?? ''),
    queryFn: ({ signal }) => {
      if (tenant === undefined) {
        throw new SpendStatusError('A tenant is required to read the spend status.');
      }
      return fetchSpendStatus(tenant, { signal });
    },
    enabled: tenant !== undefined && tenant.trim() !== '',
    retry: false,
    refetchInterval: false,
  });

/** Whether the provider could not answer. Distinct from a zero balance. */
export const isSpendStatusUnknown = (status: SpendStatus): boolean =>
  status.state === 'SPEND_STATE_UNKNOWN';

export const spendStatusLabel = (state: SpendState | undefined, t: TFunction): string => {
  switch (state) {
    case 'SPEND_STATE_FUNDED':
      return t('Funded');
    case 'SPEND_STATE_LOW':
      return t('Low');
    case 'SPEND_STATE_DEPLETED':
      return t('Depleted');
    default:
      return t('Unknown');
  }
};

export const fundingModeLabel = (mode: SpendFundingMode | undefined, t: TFunction): string => {
  switch (mode) {
    case 'SPEND_FUNDING_MODE_PREPAID_WALLET':
      return t('Prepaid wallet');
    case 'SPEND_FUNDING_MODE_POSTPAID_BUDGET':
      return t('Postpaid budget');
    default:
      return t('Not provided');
  }
};

export const unknownReasonLabel = (
  reason: SpendUnknownReason | undefined,
  t: TFunction,
): string => {
  switch (reason) {
    case 'SPEND_UNKNOWN_REASON_NOT_CONFIGURED':
      return t('Billing is not configured for this deployment.');
    case 'SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT':
      return t('The tenant has no active billing account.');
    case 'SPEND_UNKNOWN_REASON_UNSUPPORTED':
      return t('The billing provider does not report balances.');
    case 'SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE':
      return t('The billing provider could not be reached.');
    case 'SPEND_UNKNOWN_REASON_PROVIDER_REPORTED':
      return t('The billing provider could not classify this wallet.');
    default:
      return t('The reason was not reported.');
  }
};

export const eligibilityLabel = (
  eligibility: SpendProvisioningEligibility | undefined,
  t: TFunction,
): string => {
  switch (eligibility) {
    case 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE':
      return t('Eligible');
    case 'SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE':
      return t('Not eligible');
    default:
      return t('Unknown');
  }
};

/**
 * Formats an amount exactly as the provider reported it. An absent amount is
 * shown as not provided, never as zero.
 */
export const formatSpendAmount = (amount: SpendAmount | undefined, t: TFunction): string => {
  const value = amount?.amount?.trim() ?? '';
  if (value === '') {
    return t('Not provided');
  }
  const currency = amount?.currency?.trim() ?? '';
  return currency === '' ? value : `${value} ${currency}`;
};

/**
 * Formats the remaining percentage and marks a derived value, so a computed
 * figure is never presented as provider-reported.
 */
export const formatRemainingPercentage = (status: SpendStatus, t: TFunction): string => {
  const value = status.remaining_percentage?.trim() ?? '';
  if (value === '') {
    return t('Not provided');
  }
  if (status.remaining_percentage_source === 'SPEND_VALUE_SOURCE_DERIVED') {
    return t('{{percentage}}% (derived)', { percentage: value });
  }
  if (status.remaining_percentage_source === 'SPEND_VALUE_SOURCE_PROVIDER') {
    return `${value}%`;
  }
  return t('{{percentage}}% (source unknown)', { percentage: value });
};

const SPEND_AGE_PATTERN = /^(-?\d+(?:\.\d+)?)s$/;

/**
 * Formats the protobuf Duration carrying the answer's age. Unparseable text
 * is shown as received rather than replaced with an invented age.
 */
export const formatSpendAge = (staleness: string | undefined, t: TFunction): string => {
  const value = staleness?.trim() ?? '';
  if (value === '') {
    return t('Not provided');
  }
  const match = SPEND_AGE_PATTERN.exec(value);
  if (!match) {
    return value;
  }
  const seconds = Number(match[1]);
  const display = seconds < 10 ? seconds.toFixed(1) : seconds.toFixed(0);
  return t('{{seconds}} s ago', { seconds: display });
};
