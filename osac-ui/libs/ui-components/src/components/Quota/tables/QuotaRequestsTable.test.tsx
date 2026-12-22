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
    annotations: { 'osac.openshift.io/requested-delta': '16' },
    version: 2,
  },
  spec: { dimension: 'compute.vcpus', requestedValue: 48n },
  status: { state: QuotaLimitRequestState.PENDING },
});

const renderTable = (
  canWithdraw = false,
  tenant?: string,
  req = request,
  overrides: bigint[] = [],
) => {
  vi.mocked(resourceApi.useListResource).mockReturnValue({
    data: { items: [req], total: 1 },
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
        data: {
          items: overrides.map((value, index) => ({
            id: `override-${index}`,
            metadata: { name: `override-${index}`, tenant: 'tenant1', project: '' },
            spec: { dimension: 'compute.vcpus', value },
          })),
        },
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

  it('shows only the absolute requested value after a request is approved', () => {
    const approved = create(QuotaLimitRequestSchema, {
      id: 'request-vcpus-approved',
      metadata: {
        name: 'compute-vcpus-approved',
        tenant: 'tenant1',
        project: '',
        annotations: { 'osac.openshift.io/requested-delta': '16' },
        version: 2,
      },
      spec: { dimension: 'compute.vcpus', requestedValue: 48n },
      status: { state: QuotaLimitRequestState.APPROVED },
    });

    renderTable(false, undefined, approved, [48n]);

    expect(screen.getByText('Requested: 48 cores')).toBeInTheDocument();
    expect(screen.queryByText(/→/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Original request/)).not.toBeInTheDocument();
  });

  it('shows only the absolute requested value for legacy non-pending rows', () => {
    const legacy = create(QuotaLimitRequestSchema, {
      id: 'request-vcpus-legacy',
      metadata: {
        name: 'compute-vcpus-legacy',
        tenant: 'tenant1',
        project: '',
        version: 2,
      },
      spec: { dimension: 'compute.vcpus', requestedValue: 48n },
      status: { state: QuotaLimitRequestState.APPROVED },
    });

    renderTable(false, undefined, legacy, [48n]);

    expect(screen.getByText('Requested: 48 cores')).toBeInTheDocument();
    expect(screen.queryByText(/→/)).not.toBeInTheDocument();
  });

  it('uses singular units for an absolute value of one', () => {
    const approved = create(QuotaLimitRequestSchema, {
      id: 'request-vcpu-one',
      metadata: {
        name: 'compute-vcpu-one',
        tenant: 'tenant1',
        project: '',
        version: 2,
      },
      spec: { dimension: 'compute.vcpus', requestedValue: 1n },
      status: { state: QuotaLimitRequestState.APPROVED },
    });

    renderTable(false, undefined, approved, [1n]);

    expect(screen.getByText('Requested: 1 core')).toBeInTheDocument();
  });

  it('hides the original request when the snapshot matches the live delta', () => {
    renderTable();

    expect(screen.getByText('32 cores → 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Change: +16 cores')).toBeInTheDocument();
    expect(screen.queryByText(/Original request/)).not.toBeInTheDocument();
  });

  it('shows the original request when it diverges from the live delta', () => {
    renderTable(false, undefined, request, [64n]);

    expect(screen.getByText('64 cores → 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Change: -16 cores')).toBeInTheDocument();
    expect(screen.getByText('Original request: +16 cores')).toBeInTheDocument();
  });

  it('shows no actions for non-pending rows', () => {
    const approved = create(QuotaLimitRequestSchema, {
      id: 'request-vcpus-approved-actions',
      metadata: {
        name: 'compute-vcpus-approved-actions',
        tenant: 'tenant1',
        project: '',
        version: 2,
      },
      spec: { dimension: 'compute.vcpus', requestedValue: 48n },
      status: { state: QuotaLimitRequestState.APPROVED },
    });

    renderTable(false, undefined, approved, [48n]);

    expect(screen.queryByRole('button', { name: 'Review' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Deny' })).not.toBeInTheDocument();
    expect(
      screen.queryByRole('button', { name: 'Actions for vCPUs request from tenant1' }),
    ).not.toBeInTheDocument();
  });

  it('reads the effective limit from the tenant usage report in the tenant view', () => {
    renderTable(true, 'tenant1');

    expect(screen.getByText('100 cores → 48 cores')).toBeInTheDocument();
    expect(screen.getByText('Change: -52 cores')).toBeInTheDocument();
    expect(screen.getByText('Original request: +16 cores')).toBeInTheDocument();
  });

  it('confirms an approval before changing the request', async () => {
    const user = userEvent.setup();
    updateRequest.mutateAsync.mockResolvedValue({});
    renderTable();

    await user.click(screen.getByRole('button', { name: 'Review' }));

    expect(screen.getByRole('heading', { name: 'Review quota change' })).toBeInTheDocument();
    expect(updateRequest.mutateAsync).not.toHaveBeenCalled();

    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/100 cores → 48 cores/)).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Approve' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Deny' })).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Approve' }));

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

    await user.click(screen.getByRole('button', { name: 'Deny' }));

    expect(await screen.findByRole('heading', { name: /Review quota change/ })).toBeInTheDocument();
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByRole('button', { name: 'Approve' })).toBeInTheDocument();
    expect(within(dialog).getByRole('button', { name: 'Deny' })).toBeInTheDocument();

    await user.click(within(dialog).getByRole('button', { name: 'Deny' }));

    expect(updateRequest.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'request-vcpus',
        status: { state: QuotaLimitRequestState.DENIED },
      },
    });
  });

  it('confirms a withdrawal before deleting the request', async () => {
    const user = userEvent.setup();
    renderTable(true, 'tenant1');

    await user.click(
      screen.getByRole('button', { name: 'Actions for vCPUs request from tenant1' }),
    );
    const menu = screen.getByRole('menu');
    expect(within(menu).getByRole('menuitem', { name: 'Withdraw' })).toBeInTheDocument();
    expect(within(menu).queryByRole('menuitem', { name: 'Review' })).not.toBeInTheDocument();
    expect(within(menu).queryByRole('menuitem', { name: 'Deny' })).not.toBeInTheDocument();
    await user.click(within(menu).getByRole('menuitem', { name: 'Withdraw' }));

    const dialog = await screen.findByRole('dialog');
    expect(within(dialog).getByText('Withdraw vCPUs request?')).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Withdraw' }));

    expect(deleteRequest.mutate).toHaveBeenCalledWith({ id: 'request-vcpus' }, expect.anything());
  });
});
