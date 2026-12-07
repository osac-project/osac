import type { ReactNode } from 'react';
import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { renderHook, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import { CatalogPricingInputSchema } from '@osac/types/private';

import { useCatalogPricingInputs } from './catalog-pricing-inputs';
import { TestProviders } from '../../test-utils/TestProviders';

const input = (value: string) =>
  create(CatalogPricingInputSchema, {
    service: 'compute_instance',
    dimension: 'instance_type',
    value,
  });

describe('useCatalogPricingInputs', () => {
  it('loads all result pages and applies the optional filter unchanged', async () => {
    const requests: { offset?: number; limit?: number; filter?: string }[] = [];
    const filter = 'this.service == "compute_instance"';
    const { result } = renderHook(() => useCatalogPricingInputs({ filter }), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <TestProviders
          transportOverrides={{
            onCatalogPricingInputsList: (request) => {
              requests.push(request);
              return request.offset === 0
                ? { size: 1, total: 2, items: [input('small')] }
                : { size: 1, total: 2, items: [input('large')] };
            },
          }}
        >
          {children}
        </TestProviders>
      ),
    });

    await waitFor(() => expect(result.current.isSuccess).toBe(true));

    expect(result.current.data?.map((item) => item.value)).toEqual(['small', 'large']);
    expect(
      requests.map(({ offset, limit, filter: requestFilter }) => ({
        offset,
        limit,
        filter: requestFilter,
      })),
    ).toEqual([
      { limit: 100, offset: 0, filter },
      { limit: 100, offset: 1, filter },
    ]);
  });

  it('fails rather than silently returning an incomplete inventory', async () => {
    const list = vi.fn(() => ({ size: 0, total: 1, items: [] }));
    const wrapper = ({ children }: { children: ReactNode }) => (
      <TestProviders transportOverrides={{ onCatalogPricingInputsList: list }}>
        {children}
      </TestProviders>
    );
    const { result } = renderHook(() => useCatalogPricingInputs(), { wrapper });

    await waitFor(() => expect(result.current.isError).toBe(true));

    expect(result.current.data).toBeUndefined();
    expect(list).toHaveBeenCalledTimes(1);
  });

  it('propagates Connect errors for the page to classify without interpreting their body', async () => {
    const error = new ConnectError('private response body', Code.Unavailable);
    const wrapper = ({ children }: { children: ReactNode }) => (
      <TestProviders
        transportOverrides={{
          onCatalogPricingInputsList: () => {
            throw error;
          },
        }}
      >
        {children}
      </TestProviders>
    );
    const { result } = renderHook(() => useCatalogPricingInputs(), { wrapper });

    await waitFor(() =>
      expect(result.current.error).toMatchObject({
        code: Code.Unavailable,
        rawMessage: error.rawMessage,
      }),
    );
    expect(result.current.data).toBeUndefined();
  });
});
