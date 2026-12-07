import { create } from '@bufbuild/protobuf';
import { screen, waitFor, within } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaScope, QuotaThresholdSchema } from '@osac/types';

import { quotaDimensionCatalog } from './quotaDimensions';
import QuotaThresholdsMatrix from './QuotaThresholdsMatrix';
import { renderWithProviders } from '../../test-utils/TestProviders';

const mocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
}));

vi.mock('../../api/v1/quota', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/v1/quota')>();
  const thresholds = [
    create(QuotaThresholdSchema, {
      id: 'threshold-vcpus',
      metadata: { name: 'compute-vcpus', tenant: 'tenant-a', project: '' },
      spec: { dimension: 'compute.vcpus', percent: 65, scope: QuotaScope.TENANT },
    }),
  ];
  return {
    ...actual,
    useQuotaThresholds: () =>
      ({
        data: { items: thresholds },
        isLoading: false,
        error: null,
      }) as unknown as ReturnType<typeof actual.useQuotaThresholds>,
    useCreateQuotaThreshold: () =>
      ({ mutateAsync: mocks.create }) as unknown as ReturnType<
        typeof actual.useCreateQuotaThreshold
      >,
    useUpdateQuotaThreshold: () =>
      ({ mutateAsync: mocks.update }) as unknown as ReturnType<
        typeof actual.useUpdateQuotaThreshold
      >,
    useDeleteQuotaThreshold: () =>
      ({ mutateAsync: mocks.remove }) as unknown as ReturnType<
        typeof actual.useDeleteQuotaThreshold
      >,
  };
});

describe('QuotaThresholdsMatrix', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.create.mockResolvedValue({ object: { id: 'created-threshold' } });
    mocks.update.mockResolvedValue({ object: { id: 'threshold-vcpus' } });
    mocks.remove.mockResolvedValue({});
  });

  it('renders one stepper per dimension with stored and default percents', () => {
    renderWithProviders(
      <QuotaThresholdsMatrix
        tenant="tenant-a"
        dimensions={[
          {
            id: 'compute.gpu.h100',
            label: 'GPU (H100)',
            unit: 'GPUs',
            domain: 'Compute',
            order: 32,
          },
        ]}
      />,
    );

    expect(screen.getByText('Warning thresholds')).toBeInTheDocument();
    expect(
      screen.getByText(
        'Trigger in-console alerts when usage crosses each threshold. The default is 80%.',
      ),
    ).toBeInTheDocument();
    expect(screen.getByText('vCPUs (Virtual machines)')).toBeInTheDocument();
    expect(screen.getByText('GPU (H100) (Virtual machines)')).toBeInTheDocument();
    expect(screen.getByText('Control planes (Clusters)')).toBeInTheDocument();

    expect(screen.getByLabelText('vCPUs warning threshold percent')).toHaveValue(65);
    expect(screen.getByLabelText('Memory warning threshold percent')).toHaveValue(80);
    expect(screen.getByLabelText('GPU (H100) warning threshold percent')).toHaveValue(80);
    expect(screen.getByLabelText('Apply to all dimensions warning threshold percent')).toHaveValue(
      80,
    );
  });

  it('increments a stepper and saves the new percent after the debounce', async () => {
    const { user } = renderWithProviders(<QuotaThresholdsMatrix tenant="tenant-a" />);

    await user.click(screen.getByRole('button', { name: 'Increase Memory threshold' }));

    expect(screen.getByLabelText('Memory warning threshold percent')).toHaveValue(81);

    await waitFor(
      () => {
        expect(mocks.create).toHaveBeenCalledWith({
          object: {
            metadata: { name: 'compute-memory-gib-fybsz6', tenant: 'tenant-a', project: '' },
            spec: {
              dimension: 'compute.memory_gib',
              percent: 81,
              scope: QuotaScope.TENANT,
            },
          },
        });
      },
      { timeout: 2000 },
    );
  });

  it('updates an existing tenant threshold with its version and update mask', async () => {
    const { user } = renderWithProviders(<QuotaThresholdsMatrix tenant="tenant-a" />);

    await user.click(screen.getByRole('button', { name: 'Decrease vCPUs threshold' }));

    await waitFor(
      () => {
        expect(mocks.update).toHaveBeenCalledWith({
          object: {
            id: 'threshold-vcpus',
            metadata: {
              name: 'compute-vcpus',
              tenant: 'tenant-a',
              project: '',
              version: 0,
            },
            spec: {
              dimension: 'compute.vcpus',
              percent: 64,
              scope: QuotaScope.TENANT,
            },
          },
          updateMask: { paths: ['spec.percent'] },
          lock: true,
        });
      },
      { timeout: 2000 },
    );
  });

  it('applies the bulk percent to every dimension', async () => {
    const { user } = renderWithProviders(<QuotaThresholdsMatrix tenant="tenant-a" />);

    const bulkInput = screen.getByLabelText('Apply to all dimensions warning threshold percent');
    const increaseAll = screen.getByRole('button', { name: 'Increase apply-to-all threshold' });
    for (let step = 0; step < 10; step += 1) {
      await user.click(increaseAll);
    }
    expect(bulkInput).toHaveValue(90);

    await user.click(screen.getByRole('button', { name: 'Apply to all' }));

    await waitFor(() => {
      expect(screen.getByLabelText('vCPUs warning threshold percent')).toHaveValue(90);
      expect(screen.getByLabelText('Memory warning threshold percent')).toHaveValue(90);
    });
    expect(mocks.create.mock.calls.length + mocks.update.mock.calls.length).toBe(
      quotaDimensionCatalog().length,
    );
  });

  it('confirms before deleting every tenant threshold', async () => {
    const { user } = renderWithProviders(<QuotaThresholdsMatrix tenant="tenant-a" />);

    await user.click(screen.getByRole('button', { name: 'Reset defaults' }));

    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText('Reset warning thresholds?')).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Reset defaults' }));

    await waitFor(() => {
      expect(mocks.remove).toHaveBeenCalledWith({ id: 'threshold-vcpus' });
    });
    await waitFor(() => {
      expect(screen.queryByRole('dialog')).not.toBeInTheDocument();
    });
  });
});
