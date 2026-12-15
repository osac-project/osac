import { create } from '@bufbuild/protobuf';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  QuotaDefaultLimits,
  QuotaLimitRequestSchema,
  QuotaLimitRequestState,
  QuotaLimits,
  QuotaUsage,
  ServiceTier,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaRequestsTable from './QuotaRequestsTable';
import * as resourceApi from '../../../api/use-resource';

vi.mock('../../../api/use-resource', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../api/use-resource')>()),
  useListResource: vi.fn(),
  useListAllResources: vi.fn(),
  useGetResource: vi.fn(),
  useUpdateResource: vi.fn(),
  useDeleteResource: vi.fn(),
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

const renderTable = (canWithdraw = false, tenant?: string) => {
  vi.mocked(resourceApi.useListResource).mockReturnValue({
    data: { items: [request], total: 1 },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
  vi.mocked(resourceApi.useListAllResources).mockImplementation((resource: unknown) => {
    if (resource === QuotaDefaultLimits) {
      return {
        data: {
          items: [{ id: 'default-vcpus', spec: { dimension: 'compute.vcpus', value: 32n } }],
        },
        isLoading: false,
        error: undefined,
      } as never;
    }
    if (resource === QuotaLimits) {
      return {
        data: { items: [] },
        isLoading: false,
        error: undefined,
      } as never;
    }
    throw new Error('unexpected resource');
  });
  vi.mocked(resourceApi.useGetResource).mockImplementation(((service: unknown) =>
    service === QuotaUsage
      ? {
          data: {
            report: {
              dimensions: [{ dimension: 'compute.vcpus', limit: 100n, usage: 90n }],
              projects: [],
            },
          },
          isLoading: false,
          error: undefined,
          refetch: vi.fn(),
        }
      : {
          data: { enabledServices: [ServiceTier.VMAAS] },
          isLoading: false,
          error: undefined,
          refetch: vi.fn(),
        }) as never);
  return render(
    <TestProviders apiFixtures={{ enabledServices: [ServiceTier.VMAAS] }}>
      <QuotaRequestsTable
        canReview={tenant ? false : true}
        tenant={tenant}
        canWithdraw={canWithdraw}
      />
    </TestProviders>,
  );
};

describe('QuotaRequestsTable', () => {
  const updateRequest = { mutateAsync: vi.fn(), isPending: false };
  const deleteRequest = { mutate: vi.fn(), reset: vi.fn(), isPending: false };

  beforeEach(() => {
    vi.resetAllMocks();
    vi.mocked(resourceApi.useUpdateResource).mockReturnValue(updateRequest as never);
    vi.mocked(resourceApi.useDeleteResource).mockReturnValue(deleteRequest as never);
  });

  it('shows the change from the current effective limit to the requested value', () => {
    renderTable();

    expect(screen.getByText('32 cores → 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Request: +16 cores')).toBeInTheDocument();
  });

  it('reads the effective limit from the tenant usage report in the tenant view', () => {
    renderTable(true, 'tenant1');

    expect(screen.getByText('100 cores → 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Request: -52 cores')).toBeInTheDocument();
  });

  it('confirms an approval before changing the request', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    renderTable();

    await user.click(
      screen.getByRole('button', { name: 'Actions for vCPUs request from tenant1' }),
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Approve' }));

    expect(screen.getByRole('heading', { name: 'Review quota change' })).toBeInTheDocument();
    expect(updateRequest.mutateAsync).not.toHaveBeenCalled();

    const buttons = screen.getAllByRole('button', { name: 'Approve' });
    await user.click(buttons[buttons.length - 1]);

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'request-vcpus',
        status: { state: QuotaLimitRequestState.APPROVED },
      },
    });
  });

  it('denies with the danger confirmation', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    renderTable();

    await user.click(
      screen.getByRole('button', { name: 'Actions for vCPUs request from tenant1' }),
    );
    await user.click(await screen.findByRole('menuitem', { name: 'Deny' }));

    expect(await screen.findByRole('heading', { name: /Review quota change/ })).toBeInTheDocument();
    const buttons = screen.getAllByRole('button', { name: 'Deny' });
    await user.click(buttons[buttons.length - 1]);

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'request-vcpus',
        status: { state: QuotaLimitRequestState.DENIED },
      },
    });
  });

  it('confirms a withdrawal before deleting the request', async () => {
    const user = userEvent.setup();
    renderTable(true);

    await user.click(
      screen.getByRole('button', { name: 'Actions for vCPUs request from tenant1' }),
    );
    await user.click(screen.getByRole('menuitem', { name: 'Withdraw' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('Withdraw vCPUs request?')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Withdraw' }));

    expect(deleteRequest.mutate).toHaveBeenCalledWith({ id: 'request-vcpus' }, expect.anything());
  });
});
