import { type ReactNode, createElement } from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import type { TFunction } from 'i18next';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  type SpendStatus,
  SpendStatusError,
  eligibilityLabel,
  fetchSpendStatus,
  formatRemainingPercentage,
  formatSpendAge,
  formatSpendAmount,
  fundingModeLabel,
  isSpendStatusUnknown,
  parseSpendStatus,
  spendStatusLabel,
  spendStatusPath,
  unknownReasonLabel,
  useSpendStatus,
} from './spend-status';
import { UnauthorizedError, unauthenticatedEvent } from '../../utils/unauthorizedError';

const t = ((key: string, options?: Record<string, unknown>) =>
  options
    ? key.replace(/\{\{(\w+)\}\}/g, (_match, name: string) => String(options[name]))
    : key) as TFunction;

const unknownBody = {
  scope: 'SPEND_STATUS_SCOPE_TENANT',
  tenant: 'tenant1',
  state: 'SPEND_STATE_UNKNOWN',
  unknown_reason: 'SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT',
  provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN',
};

const fundedBody = {
  scope: 'SPEND_STATUS_SCOPE_TENANT',
  tenant: 'tenant1',
  funding_mode: 'SPEND_FUNDING_MODE_PREPAID_WALLET',
  balance: { amount: '120.50', currency: 'USD' },
  ceiling: { amount: '300.00', currency: 'USD' },
  remaining_percentage: '40.166666',
  remaining_percentage_source: 'SPEND_VALUE_SOURCE_DERIVED',
  state: 'SPEND_STATE_FUNDED',
  provisioning_eligibility: 'SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE',
  retrieved_at: '2026-12-09T10:00:00Z',
  staleness: '1.500s',
};

const status = (overrides: Partial<SpendStatus>): SpendStatus => ({
  tenant: 'tenant1',
  state: 'SPEND_STATE_FUNDED',
  ...overrides,
});

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

const stubFetch = (response: Response) => {
  const fetchMock = vi.fn().mockResolvedValue(response);
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
};

const hookWrapper = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return function Wrapper({ children }: { children: ReactNode }) {
    return createElement(QueryClientProvider, { client: queryClient }, children);
  };
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('spendStatusPath', () => {
  it('targets the public tenant-scoped REST route', () => {
    expect(spendStatusPath('tenant1')).toBe('/api/fulfillment/v1/spend_status/tenant1');
  });

  it('encodes a tenant name so it stays one path segment', () => {
    expect(spendStatusPath('tenant/1')).toBe('/api/fulfillment/v1/spend_status/tenant%2F1');
  });
});

describe('parseSpendStatus', () => {
  it('reads the documented snake_case body', () => {
    expect(parseSpendStatus(fundedBody)).toEqual(fundedBody);
  });

  it('keeps absent fields absent instead of defaulting them', () => {
    expect(parseSpendStatus(unknownBody)).toEqual(unknownBody);
  });

  it('rejects a body that is not an object', () => {
    expect(() => parseSpendStatus('funded')).toThrow(SpendStatusError);
  });

  it('rejects a body without a tenant', () => {
    expect(() => parseSpendStatus({ state: 'SPEND_STATE_FUNDED' })).toThrow(
      'The spend status response has no tenant.',
    );
  });

  it('rejects an unknown state instead of guessing', () => {
    expect(() => parseSpendStatus({ tenant: 'tenant1', state: 'FUNDED' })).toThrow(
      'The spend status response has an unknown state.',
    );
  });

  it('rejects a body that still carries the retired status key', () => {
    expect(() =>
      parseSpendStatus({
        tenant: 'tenant1',
        status: 'SPEND_STATE_FUNDED',
      }),
    ).toThrow('The spend status response has an unknown state.');
  });

  it('rejects the unspecified state instead of rendering a normal card', () => {
    expect(() => parseSpendStatus({ tenant: 'tenant1', state: 'SPEND_STATE_UNSPECIFIED' })).toThrow(
      'The spend status response has an unknown state.',
    );
  });

  it('rejects an unknown percentage source', () => {
    expect(() =>
      parseSpendStatus({
        tenant: 'tenant1',
        state: 'SPEND_STATE_FUNDED',
        remaining_percentage: '42.85',
        remaining_percentage_source: 'AUTHORITATIVE',
      }),
    ).toThrow('The spend status response has an unknown percentage source.');
  });

  it('rejects a malformed amount', () => {
    expect(() =>
      parseSpendStatus({
        tenant: 'tenant1',
        state: 'SPEND_STATE_FUNDED',
        balance: { amount: 120.5, currency: 'USD' },
      }),
    ).toThrow('The spend status response contains a malformed amount.');
  });
});

describe('fetchSpendStatus', () => {
  it('reads one tenant from the public REST route with the session cookie', async () => {
    const fetchMock = stubFetch(jsonResponse(fundedBody));

    await expect(fetchSpendStatus('tenant1')).resolves.toEqual(fundedBody);

    expect(fetchMock).toHaveBeenCalledWith('/api/fulfillment/v1/spend_status/tenant1', {
      method: 'GET',
      headers: { Accept: 'application/json' },
      credentials: 'same-origin',
      signal: undefined,
    });
  });

  it('rejects a response for a different tenant', async () => {
    stubFetch(jsonResponse({ ...fundedBody, tenant: 'tenant2' }));

    await expect(fetchSpendStatus('tenant1')).rejects.toThrow(
      'The spend status response belongs to a different tenant.',
    );
  });

  it('parses an unknown answer with its reason and no invented balance', async () => {
    stubFetch(jsonResponse(unknownBody));

    const parsed = await fetchSpendStatus('tenant1');

    expect(parsed.state).toBe('SPEND_STATE_UNKNOWN');
    expect(parsed.unknown_reason).toBe('SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT');
    expect(parsed.balance).toBeUndefined();
    expect(isSpendStatusUnknown(parsed)).toBe(true);
    expect(unknownReasonLabel(parsed.unknown_reason, t)).toBe(
      'The tenant has no active billing account.',
    );
  });

  it('keeps the wire percentage source so a derived value stays marked', async () => {
    stubFetch(jsonResponse(fundedBody));

    const parsed = await fetchSpendStatus('tenant1');

    expect(parsed.remaining_percentage_source).toBe('SPEND_VALUE_SOURCE_DERIVED');
    expect(formatRemainingPercentage(parsed, t)).toBe('40.166666% (derived)');
  });

  it('starts the login flow when the session has expired', async () => {
    stubFetch(new Response('', { status: 401 }));
    const listener = vi.fn();
    window.addEventListener(unauthenticatedEvent, listener);

    try {
      await expect(fetchSpendStatus('tenant1')).rejects.toBeInstanceOf(UnauthorizedError);
      expect(listener).toHaveBeenCalledTimes(1);
    } finally {
      window.removeEventListener(unauthenticatedEvent, listener);
    }
  });

  it('reports the HTTP status without parsing an error body', async () => {
    stubFetch(new Response('', { status: 500 }));

    await expect(fetchSpendStatus('tenant1')).rejects.toThrow(
      'The spend status request failed with HTTP 500.',
    );
  });

  it('rejects a body that is not the documented contract', async () => {
    stubFetch(jsonResponse({ tenant: 'tenant1' }));

    await expect(fetchSpendStatus('tenant1')).rejects.toThrow(
      'The spend status response has an unknown state.',
    );
  });

  it('refuses to read without a tenant name', async () => {
    const fetchMock = stubFetch(jsonResponse(fundedBody));

    await expect(fetchSpendStatus('  ')).rejects.toBeInstanceOf(SpendStatusError);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe('useSpendStatus', () => {
  it('reads and parses the selected tenant status', async () => {
    const fetchMock = stubFetch(jsonResponse(fundedBody));

    const { result } = renderHook(() => useSpendStatus('tenant1'), { wrapper: hookWrapper() });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data).toEqual(fundedBody);
    expect(fetchMock).toHaveBeenCalledWith(
      '/api/fulfillment/v1/spend_status/tenant1',
      expect.objectContaining({ method: 'GET', credentials: 'same-origin' }),
    );
  });

  it('does not read while no tenant is selected', () => {
    const fetchMock = stubFetch(jsonResponse(fundedBody));

    const { result } = renderHook(() => useSpendStatus(undefined), {
      wrapper: hookWrapper(),
    });

    expect(result.current.fetchStatus).toBe('idle');
    expect(result.current.data).toBeUndefined();
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('surfaces an unknown answer as data, not as an error', async () => {
    stubFetch(jsonResponse(unknownBody));

    const { result } = renderHook(() => useSpendStatus('tenant1'), { wrapper: hookWrapper() });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.state).toBe('SPEND_STATE_UNKNOWN');
    expect(result.current.error).toBeNull();
  });
});

describe('isSpendStatusUnknown', () => {
  it('is true only for the unknown state', () => {
    expect(isSpendStatusUnknown(status({ state: 'SPEND_STATE_UNKNOWN' }))).toBe(true);
    expect(isSpendStatusUnknown(status({ state: 'SPEND_STATE_DEPLETED' }))).toBe(false);
    expect(isSpendStatusUnknown(status({ state: 'SPEND_STATE_FUNDED' }))).toBe(false);
  });
});

describe('spendStatusLabel', () => {
  it.each([
    ['SPEND_STATE_FUNDED', 'Funded'],
    ['SPEND_STATE_LOW', 'Low'],
    ['SPEND_STATE_DEPLETED', 'Depleted'],
    ['SPEND_STATE_UNKNOWN', 'Unknown'],
    ['SPEND_STATE_UNSPECIFIED', 'Unknown'],
    [undefined, 'Unknown'],
  ] as const)('labels state %s as %s', (state, label) => {
    expect(spendStatusLabel(state, t)).toBe(label);
  });
});

describe('fundingModeLabel', () => {
  it.each([
    ['SPEND_FUNDING_MODE_PREPAID_WALLET', 'Prepaid wallet'],
    ['SPEND_FUNDING_MODE_POSTPAID_BUDGET', 'Postpaid budget'],
    ['SPEND_FUNDING_MODE_UNSPECIFIED', 'Not provided'],
    [undefined, 'Not provided'],
  ] as const)('labels funding mode %s as %s', (mode, label) => {
    expect(fundingModeLabel(mode, t)).toBe(label);
  });
});

describe('unknownReasonLabel', () => {
  it.each([
    ['SPEND_UNKNOWN_REASON_NOT_CONFIGURED', 'Billing is not configured for this deployment.'],
    [
      'SPEND_UNKNOWN_REASON_NO_ACTIVE_BILLING_ASSIGNMENT',
      'The tenant has no active billing account.',
    ],
    ['SPEND_UNKNOWN_REASON_UNSUPPORTED', 'The billing provider does not report balances.'],
    ['SPEND_UNKNOWN_REASON_PROVIDER_UNAVAILABLE', 'The billing provider could not be reached.'],
    [
      'SPEND_UNKNOWN_REASON_PROVIDER_REPORTED',
      'The billing provider could not classify this wallet.',
    ],
    ['SPEND_UNKNOWN_REASON_UNSPECIFIED', 'The reason was not reported.'],
    [undefined, 'The reason was not reported.'],
  ] as const)('labels reason %s with %s', (reason, label) => {
    expect(unknownReasonLabel(reason, t)).toBe(label);
  });
});

describe('eligibilityLabel', () => {
  it.each([
    ['SPEND_PROVISIONING_ELIGIBILITY_ELIGIBLE', 'Eligible'],
    ['SPEND_PROVISIONING_ELIGIBILITY_NOT_ELIGIBLE', 'Not eligible'],
    ['SPEND_PROVISIONING_ELIGIBILITY_UNKNOWN', 'Unknown'],
    [undefined, 'Unknown'],
  ] as const)('labels eligibility %s as %s', (eligibility, label) => {
    expect(eligibilityLabel(eligibility, t)).toBe(label);
  });
});

describe('formatSpendAmount', () => {
  it('never renders an absent amount as zero', () => {
    expect(formatSpendAmount(undefined, t)).toBe('Not provided');
    expect(formatSpendAmount({}, t)).toBe('Not provided');
    expect(formatSpendAmount({ amount: '  ', currency: 'USD' }, t)).toBe('Not provided');
  });

  it('formats the amount exactly as reported', () => {
    expect(formatSpendAmount({ amount: '120.50', currency: 'USD' }, t)).toBe('120.50 USD');
    expect(formatSpendAmount({ amount: '0.00', currency: 'USD' }, t)).toBe('0.00 USD');
  });

  it('keeps an amount without a currency instead of inventing one', () => {
    expect(formatSpendAmount({ amount: '120.50' }, t)).toBe('120.50');
  });
});

describe('formatRemainingPercentage', () => {
  it('marks a derived percentage', () => {
    expect(
      formatRemainingPercentage(
        status({
          remaining_percentage: '42.85',
          remaining_percentage_source: 'SPEND_VALUE_SOURCE_DERIVED',
        }),
        t,
      ),
    ).toBe('42.85% (derived)');
  });

  it('leaves a provider-reported percentage unmarked', () => {
    expect(
      formatRemainingPercentage(
        status({
          remaining_percentage: '42.85',
          remaining_percentage_source: 'SPEND_VALUE_SOURCE_PROVIDER',
        }),
        t,
      ),
    ).toBe('42.85%');
  });

  it('shows not provided when the server omits the percentage', () => {
    expect(formatRemainingPercentage(status({}), t)).toBe('Not provided');
  });

  it('does not present a percentage without a known source as authoritative', () => {
    expect(
      formatRemainingPercentage(
        status({
          remaining_percentage: '42.85',
          remaining_percentage_source: 'SPEND_VALUE_SOURCE_UNSPECIFIED',
        }),
        t,
      ),
    ).toBe('42.85% (source unknown)');
    expect(formatRemainingPercentage(status({ remaining_percentage: '42.85' }), t)).toBe(
      '42.85% (source unknown)',
    );
  });
});

describe('formatSpendAge', () => {
  it('formats a protobuf duration with sub-second precision under ten seconds', () => {
    expect(formatSpendAge('1.500s', t)).toBe('1.5 s ago');
  });

  it('drops the fraction for longer ages', () => {
    expect(formatSpendAge('12.000s', t)).toBe('12 s ago');
  });

  it('shows not provided when the server omits the age', () => {
    expect(formatSpendAge(undefined, t)).toBe('Not provided');
  });

  it('shows unparseable text as received', () => {
    expect(formatSpendAge('soon', t)).toBe('soon');
  });
});
