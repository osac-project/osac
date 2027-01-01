import { useState } from 'react';
import type { ReactElement } from 'react';
import { create } from '@bufbuild/protobuf';
import { BinaryWriter, WireType } from '@bufbuild/protobuf/wire';
import { Code, ConnectError } from '@connectrpc/connect';
import { QueryClient } from '@tanstack/react-query';
import { act, screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  PriceEstimateSchema,
  PriceEstimateStatus,
  type PriceEstimatesCreateRequest,
  type PriceEstimatesCreateResponse,
  PriceEstimatesCreateResponseSchema,
} from '@osac/types';

import PriceEstimate from './PriceEstimate';
import {
  type RenderWithProvidersOptions,
  renderWithProviders,
} from '../../test-utils/TestProviders';

const requestFor = (project: string) => ({
  configuration: {
    project,
    service: { case: 'computeInstance' as const, value: { catalogItem: { id: 'catalog-ref' } } },
  },
});

const responseFor = (
  hourlyAmount: string,
  monthlyAmount: string,
  description = 'Compute capacity',
  components = [{ description, hourlyAmount, monthlyAmount }],
  currencyCode = 'USD',
): PriceEstimatesCreateResponse =>
  create(PriceEstimatesCreateResponseSchema, {
    object: create(PriceEstimateSchema, {
      currencyCode,
      components,
      hourlyAmount,
      monthlyAmount,
      status: PriceEstimateStatus.CURRENT,
    }),
  });

const renderEstimate = (
  ui: ReactElement,
  transportOverrides: RenderWithProvidersOptions['transportOverrides'] = {},
  options: Pick<RenderWithProvidersOptions, 'queryClient' | 'session'> = {},
) =>
  renderWithProviders(ui, {
    session: { role: 'tenant-user' },
    ...options,
    transportOverrides,
  });

const errorWithReason = (reason: string): ConnectError => {
  const error = new ConnectError(
    'rate-card-id rc-1 correlation-id trace-2 provider-native-id pn-3',
    Code.FailedPrecondition,
  );
  error.details = [
    {
      type: 'google.rpc.ErrorInfo',
      value: new BinaryWriter().tag(1, WireType.LengthDelimited).string(reason).finish(),
    },
  ] as never;
  return error;
};

describe('PriceEstimate', () => {
  it('debounces requests and renders the hourly and monthly estimate', async () => {
    const onPriceEstimateCreate = vi.fn((_request: PriceEstimatesCreateRequest) =>
      responseFor('3.7100', '2708.3000'),
    );
    const { user } = renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('$3.71/hr · $2,708/mo per instance')).toBeInTheDocument();
    expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
    expect(onPriceEstimateCreate.mock.calls[0]?.[0].configuration?.project).toBe('project-a');
    expect(
      screen.queryByText(/An estimate is not available for this configuration right now/),
    ).not.toBeInTheDocument();
    expect(screen.queryByText(/OSAC-derived/)).not.toBeInTheDocument();
    expect(screen.queryByText('Price may vary')).not.toBeInTheDocument();
    expect(
      screen.queryByText(/estimate prices the catalog or template boot disk/),
    ).not.toBeInTheDocument();

    await user.click(screen.getByText('$3.71/hr · $2,708/mo per instance'));
  });

  it('labels the estimate when the catalog item says the price may vary', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('3.7100', '2708.3000'));
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive priceMayVary />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('$3.71/hr · $2,708/mo per instance')).toBeInTheDocument();
    expect(screen.getByText('Price may vary')).toBeInTheDocument();
  });

  it('notes that the estimate prices the catalog storage defaults when the selections are editable', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('3.7100', '2708.3000'));
    renderEstimate(
      <PriceEstimate request={requestFor('project-a')} isActive pricesCatalogStorage />,
      { onPriceEstimateCreate },
    );

    expect(await screen.findByText('$3.71/hr · $2,708/mo per instance')).toBeInTheDocument();
    expect(
      screen.getByText(
        'The estimate prices the catalog or template boot disk and image, not the selections below.',
      ),
    ).toBeInTheDocument();
  });

  it('formats non-USD currencies using their minor units', async () => {
    const onPriceEstimateCreate = vi.fn(() =>
      responseFor('3.7100', '2708.3000', 'Compute capacity', undefined, 'EUR'),
    );
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('€3.71/hr · €2,708/mo per instance')).toBeInTheDocument();
  });

  it('falls back to the decimal amount and currency code when the code is invalid', async () => {
    const onPriceEstimateCreate = vi.fn(() =>
      responseFor('3.7100', '2708.3000', 'Compute capacity', undefined, 'INVALID'),
    );
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(
      await screen.findByText('3.71 INVALID/hr · 2708 INVALID/mo per instance'),
    ).toBeInTheDocument();
  });

  it('does not repeat the create request when the global query default polls every 10 seconds', async () => {
    vi.useFakeTimers();
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false, refetchInterval: 10_000 } },
    });
    const onPriceEstimateCreate = vi.fn(() => responseFor('3.7100', '2708.3000'));

    try {
      renderEstimate(
        <PriceEstimate request={requestFor('project-a')} isActive />,
        { onPriceEstimateCreate },
        { queryClient },
      );
      await act(async () => {
        await vi.advanceTimersByTimeAsync(400);
      });
      expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(10_001);
      });

      expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('maps billing reasons without exposing error details or ids', async () => {
    const onPriceEstimateCreate = vi.fn(() => {
      throw errorWithReason('BILLING_COVERAGE_GAP');
    });
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(
      await screen.findByText('Pricing information is incomplete for this configuration.'),
    ).toBeInTheDocument();
    expect(
      screen.queryByText(/rate-card-id|correlation-id|provider-native-id|rc-1|trace-2|pn-3/i),
    ).not.toBeInTheDocument();
  });

  it('does not request an incomplete or inactive estimate', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    const { rerender } = renderEstimate(<PriceEstimate isActive />, { onPriceEstimateCreate });

    expect(
      await screen.findByText('Complete all required selections to see an estimate.'),
    ).toBeInTheDocument();
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();

    rerender(<PriceEstimate request={requestFor('project-a')} isActive={false} />);
    await new Promise((resolve) => window.setTimeout(resolve, 450));
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('restarts the debounce when the configuration changes and requests only the latest one', async () => {
    vi.useFakeTimers();
    const onPriceEstimateCreate = vi.fn((_request: PriceEstimatesCreateRequest) =>
      responseFor('2.00', '1460.00'),
    );

    try {
      const { rerender } = renderEstimate(
        <PriceEstimate request={requestFor('project-old')} isActive />,
        { onPriceEstimateCreate },
      );

      expect(onPriceEstimateCreate).not.toHaveBeenCalled();
      await act(async () => {
        await vi.advanceTimersByTimeAsync(250);
      });
      rerender(<PriceEstimate request={requestFor('project-new')} isActive />);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(250);
      });
      expect(onPriceEstimateCreate).not.toHaveBeenCalled();

      await act(async () => {
        await vi.advanceTimersByTimeAsync(150);
      });
      expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
      expect(onPriceEstimateCreate.mock.calls[0]?.[0].configuration?.project).toBe('project-new');
    } finally {
      vi.useRealTimers();
    }
  });

  it('does not request or display estimates for unsupported service types', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderEstimate(
      <PriceEstimate
        request={{
          configuration: { service: { case: 'bareMetalInstance', value: {} } },
        }}
        isActive
      />,
      { onPriceEstimateCreate },
    );

    expect(screen.queryByText('Estimated Rate')).not.toBeInTheDocument();
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 450));
    });
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('renders nothing for a successful response with no billable components', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00', 'unused', []));
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    await waitFor(() => expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText('Estimated Rate')).not.toBeInTheDocument());
    expect(screen.queryByText('$1.00/hr · $730/mo per instance')).not.toBeInTheDocument();
    expect(
      screen.queryByText(/An estimate is not available for this configuration right now/),
    ).not.toBeInTheDocument();
  });

  it('replaces a shown rate with the failure message when a refresh fails', async () => {
    let call = 0;
    const onPriceEstimateCreate = vi.fn((_request: PriceEstimatesCreateRequest) => {
      call += 1;
      if (call === 1) {
        return responseFor('2.00', '1460.00');
      }
      throw errorWithReason('BILLING_COVERAGE_GAP');
    });
    const Harness = () => {
      const [active, setActive] = useState(true);
      return (
        <>
          <button type="button" onClick={() => setActive((current) => !current)}>
            Toggle review
          </button>
          <PriceEstimate request={requestFor('project-a')} isActive={active} />
        </>
      );
    };
    const { user } = renderEstimate(<Harness />, { onPriceEstimateCreate });

    expect(await screen.findByText('$2.00/hr · $1,460/mo per instance')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Toggle review' }));
    await user.click(screen.getByRole('button', { name: 'Toggle review' }));
    expect(
      await screen.findByText('Pricing information is incomplete for this configuration.'),
    ).toBeInTheDocument();
    expect(screen.queryByText('$2.00/hr · $1,460/mo per instance')).not.toBeInTheDocument();
  });

  it('keeps the newest configuration visible when an older response resolves later', async () => {
    let resolveOld: ((response: PriceEstimatesCreateResponse) => void) | undefined;
    const onPriceEstimateCreate = vi.fn(
      async ({ configuration }: { configuration?: { project: string } }) => {
        if (configuration?.project === 'project-old') {
          return await new Promise<PriceEstimatesCreateResponse>((resolve) => {
            resolveOld = resolve;
          });
        }
        return responseFor('2.00', '1460.00', 'Current configuration');
      },
    );
    const Harness = () => {
      const [project, setProject] = useState('project-old');
      return (
        <>
          <button type="button" onClick={() => setProject('project-new')}>
            Change configuration
          </button>
          <PriceEstimate request={requestFor(project)} isActive />
        </>
      );
    };
    const { user } = renderEstimate(<Harness />, { onPriceEstimateCreate });

    await waitFor(() => expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1));
    await user.click(screen.getByRole('button', { name: 'Change configuration' }));
    expect(await screen.findByText('$2.00/hr · $1,460/mo per instance')).toBeInTheDocument();
    expect(onPriceEstimateCreate).toHaveBeenCalledTimes(2);

    await act(async () => {
      resolveOld?.(responseFor('9.99', '7292.70', 'Old configuration'));
      await Promise.resolve();
    });
    expect(screen.getByText('$2.00/hr · $1,460/mo per instance')).toBeInTheDocument();
    expect(screen.queryByText('$9.99/hr · $7,293/mo per instance')).not.toBeInTheDocument();
  });

  it('renders nothing and does not estimate for a platform admin', async () => {
    const onBillingProviderStatusGet = vi.fn(() => {
      throw new Error('billing status must not be read for the estimate');
    });
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderEstimate(
      <PriceEstimate request={requestFor('project-a')} isActive />,
      { onBillingProviderStatusGet, onPriceEstimateCreate },
      { session: { role: 'admin' } },
    );

    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 450));
    });
    expect(screen.queryByText('Estimated Rate')).not.toBeInTheDocument();
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('estimates for a tenant without reading the private billing status', async () => {
    const onBillingProviderStatusGet = vi.fn(() => {
      throw new Error('billing status must not be read for the estimate');
    });
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderEstimate(
      <PriceEstimate request={requestFor('project-a')} isActive />,
      { onBillingProviderStatusGet, onPriceEstimateCreate },
      { session: { role: 'tenant-user' } },
    );

    await waitFor(() => expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1));
    expect(screen.getByText('Estimated Rate')).toBeInTheDocument();
    expect(onBillingProviderStatusGet).not.toHaveBeenCalled();
  });

  it('hides the estimate for a tenant when billing is not configured', async () => {
    const onPriceEstimateCreate = vi.fn(() => {
      throw errorWithReason('BILLING_NOT_CONFIGURED');
    });
    renderEstimate(
      <PriceEstimate request={requestFor('project-a')} isActive />,
      { onPriceEstimateCreate },
      { session: { role: 'tenant-user' } },
    );

    await waitFor(() => expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(screen.queryByText('Estimated Rate')).not.toBeInTheDocument());
    expect(screen.queryByText('Estimate unavailable')).not.toBeInTheDocument();
  });
});
