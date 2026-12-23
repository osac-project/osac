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
import {
  BillingProviderState,
  BillingProviderStatusesGetResponseSchema,
} from '@osac/types/private';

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
    ...options,
    transportOverrides: {
      onBillingProviderStatusGet: () =>
        create(BillingProviderStatusesGetResponseSchema, {
          object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
        }),
      ...transportOverrides,
    },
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
  it('debounces requests and renders OSAC-derived totals and a collapsible breakdown', async () => {
    const onPriceEstimateCreate = vi.fn((_request: PriceEstimatesCreateRequest) =>
      responseFor('3.7100', '2708.3000'),
    );
    const { user } = renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('Est. $3.71/hr')).toBeInTheDocument();
    expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
    expect(onPriceEstimateCreate.mock.calls[0]?.[0].configuration?.project).toBe('project-a');
    expect(screen.getByText('Hourly estimate (OSAC-derived)')).toBeInTheDocument();
    expect(screen.getByText('Monthly estimate (OSAC-derived)')).toBeInTheDocument();
    expect(screen.getByText('$2,708.30')).toBeInTheDocument();
    expect(
      screen.getByText(
        /a month is 730 hours by OSAC convention.*not a provider quote, charge, invoice, or tenant contract price/i,
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('Compute capacity')).not.toBeVisible();

    await user.click(screen.getByRole('button', { name: 'Component breakdown' }));
    expect(screen.getByText('Compute capacity')).toBeInTheDocument();
    expect(screen.getByText('$3.71/hr · $2,708.30/month')).toBeInTheDocument();
  });

  it('formats non-USD currencies using their minor units', async () => {
    const onPriceEstimateCreate = vi.fn(() =>
      responseFor('3.7100', '2708.3000', 'Compute capacity', undefined, 'EUR'),
    );
    const { user } = renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('Est. €3.71/hr')).toBeInTheDocument();
    expect(screen.getByText('€2,708.30')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Component breakdown' }));
    expect(screen.getByText('€3.71/hr · €2,708.30/month')).toBeInTheDocument();
  });

  it('falls back to the decimal amount and currency code when the code is invalid', async () => {
    const onPriceEstimateCreate = vi.fn(() =>
      responseFor('3.7100', '2708.3000', 'Compute capacity', undefined, 'INVALID'),
    );
    const { user } = renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('Est. 3.7100 INVALID/hr')).toBeInTheDocument();
    expect(screen.getByText('2708.3000 INVALID')).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Component breakdown' }));
    expect(screen.getByText('3.7100 INVALID/hr · 2708.3000 INVALID/month')).toBeInTheDocument();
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

    expect(await screen.findByText('Estimate unavailable')).toBeInTheDocument();
    expect(
      screen.getByText('Pricing information is incomplete for this configuration.'),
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
    const onPriceEstimateCreate = vi.fn((_request: PriceEstimatesCreateRequest) =>
      responseFor('2.00', '1460.00'),
    );
    const { rerender } = renderEstimate(
      <PriceEstimate request={requestFor('project-old')} isActive />,
      { onPriceEstimateCreate },
    );

    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 250));
    });
    rerender(<PriceEstimate request={requestFor('project-new')} isActive />);
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 250));
    });
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();

    expect(await screen.findByText('Est. $2.00/hr')).toBeInTheDocument();
    expect(onPriceEstimateCreate).toHaveBeenCalledTimes(1);
    expect(onPriceEstimateCreate.mock.calls[0]?.[0].configuration?.project).toBe('project-new');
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

    expect(screen.queryByText('Estimated cost')).not.toBeInTheDocument();
    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 450));
    });
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('does not display a total when the response has no billable components', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00', 'unused', []));
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onPriceEstimateCreate,
    });

    expect(await screen.findByText('Estimate unavailable')).toBeInTheDocument();
    expect(screen.queryByText('Est. $1.00/hr')).not.toBeInTheDocument();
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
    expect(await screen.findByText('Est. $2.00/hr')).toBeInTheDocument();
    expect(onPriceEstimateCreate).toHaveBeenCalledTimes(2);

    await act(async () => {
      resolveOld?.(responseFor('9.99', '7292.70', 'Old configuration'));
      await Promise.resolve();
    });
    expect(screen.getByText('Est. $2.00/hr')).toBeInTheDocument();
    expect(screen.queryByText('Est. $9.99/hr')).not.toBeInTheDocument();
  });

  it('shows nothing and does not estimate when billing is not configured', async () => {
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderWithProviders(<PriceEstimate request={requestFor('project-a')} isActive />, {
      transportOverrides: {
        onBillingProviderStatusGet: () =>
          create(BillingProviderStatusesGetResponseSchema, {
            object: { state: BillingProviderState.NOT_CONFIGURED },
          }),
        onPriceEstimateCreate,
      },
    });

    await act(async () => {
      await new Promise((resolve) => window.setTimeout(resolve, 450));
    });
    expect(screen.queryByText('Estimated cost')).not.toBeInTheDocument();
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('shows nothing when the billing-status read fails', async () => {
    const onBillingProviderStatusGet = vi.fn(() => {
      throw new ConnectError('permission denied', Code.PermissionDenied);
    });
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderEstimate(<PriceEstimate request={requestFor('project-a')} isActive />, {
      onBillingProviderStatusGet,
      onPriceEstimateCreate,
    });

    await waitFor(() => expect(onBillingProviderStatusGet).toHaveBeenCalledTimes(1));
    expect(screen.queryByText('Estimated cost')).not.toBeInTheDocument();
    expect(
      screen.queryByText('You do not have permission to estimate this configuration.'),
    ).not.toBeInTheDocument();
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });

  it('does not read billing status or show estimate messaging without permission', () => {
    const onBillingProviderStatusGet = vi.fn(() =>
      create(BillingProviderStatusesGetResponseSchema, {
        object: { state: BillingProviderState.AVAILABLE, providerKey: 'm360' },
      }),
    );
    const onPriceEstimateCreate = vi.fn(() => responseFor('1.00', '730.00'));
    renderEstimate(
      <PriceEstimate request={requestFor('project-a')} isActive />,
      { onBillingProviderStatusGet, onPriceEstimateCreate },
      { session: { role: 'tenant-user' } },
    );

    expect(screen.queryByText('Estimated cost')).not.toBeInTheDocument();
    expect(onBillingProviderStatusGet).not.toHaveBeenCalled();
    expect(onPriceEstimateCreate).not.toHaveBeenCalled();
  });
});
