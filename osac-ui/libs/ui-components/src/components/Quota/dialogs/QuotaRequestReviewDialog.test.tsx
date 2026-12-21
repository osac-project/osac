import { create } from '@bufbuild/protobuf';
import { Code, ConnectError } from '@connectrpc/connect';
import { act, render, screen, waitFor } from '@testing-library/react';
import { describe, expect, it, vi } from 'vitest';

import {
  QuotaLimitRequestSchema,
  QuotaLimitRequestState,
  QuotaUsageDimensionSchema,
  type QuotaUsageReport,
  QuotaUsageReportSchema,
  ServiceTier,
} from '@osac/types';
import {
  type MockTransportOverrides,
  createMockConnectTransport,
} from '@osac/ui-components/test-utils/createMockConnectTransport';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaRequestReviewDialog from './QuotaRequestReviewDialog';

const request = create(QuotaLimitRequestSchema, {
  id: 'request-vcpus',
  metadata: {
    name: 'compute-vcpus',
    tenant: 'tenant1',
    project: '',
    annotations: { 'osac.openshift.io/requested-delta': '16' },
    version: 2,
  },
  spec: { dimension: 'compute.vcpus', requestedValue: 48n },
  status: { state: QuotaLimitRequestState.PENDING },
});

const usageReport = (limit: bigint): QuotaUsageReport =>
  create(QuotaUsageReportSchema, {
    tenant: 'tenant1',
    dimensions: [
      create(QuotaUsageDimensionSchema, {
        dimension: 'compute.vcpus',
        limit,
        usage: 0n,
      }),
    ],
    projects: [],
  });

const renderDialog = (overrides: MockTransportOverrides = {}) => {
  const transport = createMockConnectTransport({ enabledServices: [ServiceTier.VMAAS] }, overrides);
  render(
    <TestProviders transport={transport} apiFixtures={{ enabledServices: [ServiceTier.VMAAS] }}>
      <QuotaRequestReviewDialog request={request} onClose={vi.fn()} />
    </TestProviders>,
  );
};

describe('QuotaRequestReviewDialog', () => {
  it('separates the live change from the original request', async () => {
    renderDialog({ onQuotaUsageGet: () => ({ report: usageReport(100n) }) });

    expect(await screen.findByText('100 cores → 48 cores (-52 cores)')).toBeInTheDocument();
    expect(screen.getByText('-52 cores')).toBeInTheDocument();
    expect(screen.getByText('+16 cores')).toBeInTheDocument();
    expect(
      screen.getByText('Approving sets this as the tenant override.', { exact: false }),
    ).toBeInTheDocument();
    expect(
      screen.getByText('Denying changes no limit. The request becomes final.', { exact: false }),
    ).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Approve' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Deny' })).toBeInTheDocument();
  });

  it('does not treat a loading usage report as a zero limit', async () => {
    let resolveUsage: ((value: { report: QuotaUsageReport }) => void) | undefined;
    const pendingUsage = new Promise<{ report: QuotaUsageReport }>((resolve) => {
      resolveUsage = resolve;
    });
    renderDialog({ onQuotaUsageGet: () => pendingUsage });

    expect(screen.getByLabelText('Loading current limit…')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Approve' })).toBeDisabled();
    expect(screen.queryByText(/0 cores →/)).not.toBeInTheDocument();

    await act(async () => {
      resolveUsage?.({ report: usageReport(0n) });
      await pendingUsage;
    });

    await waitFor(() => expect(screen.getByRole('button', { name: 'Approve' })).toBeEnabled());
    expect(screen.getAllByText(/0 cores/).length).toBeGreaterThan(0);
  });

  it('shows an error instead of a zero baseline when usage fails', async () => {
    renderDialog({
      onQuotaUsageGet: () => {
        throw new ConnectError('usage unavailable', Code.Unavailable);
      },
    });

    expect(await screen.findByText('Failed to load the current limit')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Approve' })).toBeDisabled();
    expect(screen.queryByText(/0 cores →/)).not.toBeInTheDocument();
  });

  it('keeps denial available when usage fails', async () => {
    renderDialog({
      onQuotaUsageGet: () => {
        throw new ConnectError('usage unavailable', Code.Unavailable);
      },
    });

    expect(await screen.findByText('Failed to load the current limit')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Deny' })).toBeEnabled();
  });
});
