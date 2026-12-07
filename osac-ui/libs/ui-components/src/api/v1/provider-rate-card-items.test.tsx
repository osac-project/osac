import type { ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { ProviderRateCardItemSchema } from '@osac/types/private';
import type { ProviderRateCardItemsListRequest } from '@osac/types/private';
import type { MockTransportOverrides } from '@osac/ui-components/test-utils/createMockConnectTransport';

import { useProviderRateCardItems } from './provider-rate-card-items';
import { TestProviders } from '../../test-utils/TestProviders';

const rate = (amount: string) =>
  create(ProviderRateCardItemSchema, {
    service: 'compute_instance',
    currencyCode: 'USD',
    dimension: 'instance_type',
    rate: { amount, unit: 'second' },
  });

type RateListOverride = NonNullable<MockTransportOverrides['onProviderRateCardItemsList']>;

const wrapper = (children: ReactNode, onProviderRateCardItemsList: RateListOverride) => (
  <TestProviders transportOverrides={{ onProviderRateCardItemsList }}>{children}</TestProviders>
);

describe('useProviderRateCardItems', () => {
  it('does not list until currency is non-empty', async () => {
    const list = vi.fn(() => ({ size: 0, total: 0, items: [] }));
    const { result, rerender } = renderHook(
      ({ currencyCode }) => useProviderRateCardItems({ service: 'compute_instance', currencyCode }),
      {
        initialProps: { currencyCode: '' },
        wrapper: ({ children }: { children: ReactNode }) => wrapper(children, list),
      },
    );

    expect(result.current.fetchStatus).toBe('idle');
    expect(list).not.toHaveBeenCalled();
    rerender({ currencyCode: 'USD' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(list).toHaveBeenCalledOnce();
  });

  it('does not list for a whitespace-only currency code', async () => {
    const list = vi.fn(() => ({ size: 0, total: 0, items: [] }));
    const { result } = renderHook(
      () => useProviderRateCardItems({ service: 'compute_instance', currencyCode: '   ' }),
      {
        wrapper: ({ children }: { children: ReactNode }) => wrapper(children, list),
      },
    );

    await waitFor(() => expect(result.current.fetchStatus).toBe('idle'));
    expect(list).not.toHaveBeenCalled();
  });

  it('uppercases only three-letter currency input and forwards all filters across pages', async () => {
    const requests: ProviderRateCardItemsListRequest[] = [];
    const { result } = renderHook(
      () =>
        useProviderRateCardItems({ service: 'cluster', currencyCode: 'usd', tenantId: 'tenant-1' }),
      {
        wrapper: ({ children }: { children: ReactNode }) =>
          wrapper(children, (request) => {
            requests.push(request);
            return request.offset === 0
              ? { size: 1, total: 2, items: [rate('1.25')] }
              : { size: 1, total: 2, items: [rate('2.50')] };
          }),
      },
    );

    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(result.current.data?.map(({ rate: itemRate }) => itemRate?.amount)).toEqual([
      '1.25',
      '2.50',
    ]);
    expect(
      requests.map(({ offset, limit, service, currencyCode, tenantId }) => ({
        limit,
        offset,
        service,
        currencyCode,
        tenantId,
      })),
    ).toEqual([
      { limit: 100, offset: 0, service: 'cluster', currencyCode: 'USD', tenantId: 'tenant-1' },
      { limit: 100, offset: 1, service: 'cluster', currencyCode: 'USD', tenantId: 'tenant-1' },
    ]);
  });

  it('preserves non-three-letter currency input and rejects incomplete pagination', async () => {
    const requests: ProviderRateCardItemsListRequest[] = [];
    const list = vi.fn((request: ProviderRateCardItemsListRequest) => {
      requests.push(request);
      return { size: 0, total: 1, items: [] };
    });
    const { result } = renderHook(
      () => useProviderRateCardItems({ service: 'compute_instance', currencyCode: ' usd ' }),
      {
        wrapper: ({ children }: { children: ReactNode }) => wrapper(children, list),
      },
    );

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.data).toBeUndefined();
    expect(list).toHaveBeenCalledOnce();
    expect(requests.map(({ currencyCode }) => currencyCode)).toEqual([' usd ']);
    expect(result.current.error).toMatchObject({
      message: 'The list ended before all results were loaded.',
    });
  });

  it('propagates errors without exposing a partial result as data', async () => {
    const { result } = renderHook(
      () => useProviderRateCardItems({ service: 'compute_instance', currencyCode: 'USD' }),
      {
        wrapper: ({ children }: { children: ReactNode }) =>
          wrapper(children, () => {
            throw new ConnectError('private rate body', Code.Unavailable);
          }),
      },
    );

    await waitFor(() => expect(result.current.error).toBeInstanceOf(ConnectError));
    expect(result.current.data).toBeUndefined();
  });
});
