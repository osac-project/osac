import { create } from '@bufbuild/protobuf';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { QuotaLimitRequestSchema, QuotaLimitRequestState } from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaRequestsTable from './QuotaRequestsTable';
import * as resourceApi from '../../api/use-resource';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/use-resource', () => ({
  useListResource: vi.fn(),
  useGetResource: vi.fn(() => ({
    data: { enabledServices: [] },
    isLoading: false,
    error: undefined,
    refetch: vi.fn(),
  })),
}));

vi.mock('../../api/v1/quota', () => ({
  quotaLimitRequestsFilter: vi.fn(() => undefined),
  useUpdateQuotaLimitRequest: vi.fn(),
  useDeleteQuotaLimitRequest: vi.fn(),
}));

const request = create(QuotaLimitRequestSchema, {
  id: 'request-vcpus',
  metadata: {
    name: 'compute-vcpus',
    tenant: 'tenant1',
    project: '',
    version: 2,
  },
  spec: { dimension: 'compute.vcpus', requestedValue: 48n },
  status: { state: QuotaLimitRequestState.PENDING },
});

const renderTable = () => {
  vi.mocked(resourceApi.useListResource).mockReturnValue({
    data: { items: [request], total: 1 },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
  return render(
    <TestProviders>
      <QuotaRequestsTable canReview canWithdraw={false} />
    </TestProviders>,
  );
};

describe('QuotaRequestsTable', () => {
  const updateRequest = { mutateAsync: vi.fn(), isPending: false };
  const deleteRequest = { mutateAsync: vi.fn(), isPending: false };

  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(quotaApi.quotaLimitRequestsFilter).mockReturnValue(undefined);
    vi.mocked(quotaApi.useUpdateQuotaLimitRequest).mockReturnValue(updateRequest as never);
    vi.mocked(quotaApi.useDeleteQuotaLimitRequest).mockReturnValue(deleteRequest as never);
  });

  it('confirms an approval before changing the request', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Actions for vCPUs request' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Approve' }));

    expect(screen.getByRole('heading', { name: 'Approve quota request?' })).toBeInTheDocument();
    expect(updateRequest.mutateAsync).not.toHaveBeenCalled();

    const buttons = screen.getAllByRole('button', { name: 'Approve' });
    await user.click(buttons[buttons.length - 1]);

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'request-vcpus',
        metadata: { name: 'compute-vcpus', tenant: 'tenant1', version: 2 },
        status: { state: QuotaLimitRequestState.APPROVED },
      },
      updateMask: { paths: ['status.state'] },
      lock: true,
    });
  });

  it('denies with the danger confirmation', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Actions for vCPUs request' }));
    await user.click(await screen.findByRole('menuitem', { name: 'Deny' }));

    expect(await screen.findByRole('heading', { name: /Deny quota request/ })).toBeInTheDocument();
    const buttons = screen.getAllByRole('button', { name: 'Deny' });
    await user.click(buttons[buttons.length - 1]);

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'request-vcpus',
        metadata: { name: 'compute-vcpus', tenant: 'tenant1', version: 2 },
        status: { state: QuotaLimitRequestState.DENIED },
      },
      updateMask: { paths: ['status.state'] },
      lock: true,
    });
  });
});
