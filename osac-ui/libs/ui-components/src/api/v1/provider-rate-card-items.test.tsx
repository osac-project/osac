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
  it('does not list while disabled and lists once enabled', async () => {
    const list = vi.fn(() => ({ size: 0, total: 0, items: [] }));
    const { result, rerender } = renderHook(
      ({ enabled }) => useProviderRateCardItems({ enabled }),
      {
        initialProps: { enabled: false },
        wrapper: ({ children }: { children: ReactNode }) => wrapper(children, list),
      },
    );

    expect(result.current.fetchStatus).toBe('idle');
    expect(list).not.toHaveBeenCalled();
    rerender({ enabled: true });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(list).toHaveBeenCalledOnce();
  });

  it('forwards only the tenant filter and paginates the full list', async () => {
    const requests: ProviderRateCardItemsListRequest[] = [];
    const { result } = renderHook(() => useProviderRateCardItems({ tenantId: 'tenant-1' }), {
      wrapper: ({ children }: { children: ReactNode }) =>
        wrapper(children, (request) => {
          requests.push(request);
          return request.offset === 0
            ? { size: 1, total: 2, items: [rate('1.25')] }
            : { size: 1, total: 2, items: [rate('2.50')] };
        }),
    });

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
      { limit: 100, offset: 0, service: undefined, currencyCode: undefined, tenantId: 'tenant-1' },
      { limit: 100, offset: 1, service: undefined, currencyCode: undefined, tenantId: 'tenant-1' },
    ]);
  });

  it('rejects incomplete pagination without exposing partial data', async () => {
    const list = vi.fn(() => ({ size: 0, total: 1, items: [] }));
    const { result } = renderHook(() => useProviderRateCardItems(), {
      wrapper: ({ children }: { children: ReactNode }) => wrapper(children, list),
    });

    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.data).toBeUndefined();
    expect(list).toHaveBeenCalledOnce();
    expect(result.current.error).toMatchObject({
      message: 'The list ended before all results were loaded.',
    });
  });

  it('propagates errors without exposing a partial result as data', async () => {
    const { result } = renderHook(() => useProviderRateCardItems(), {
      wrapper: ({ children }: { children: ReactNode }) =>
        wrapper(children, () => {
          throw new ConnectError('private rate body', Code.Unavailable);
        }),
    });

    await waitFor(() => expect(result.current.error).toBeInstanceOf(ConnectError));
    expect(result.current.data).toBeUndefined();
  });
});
