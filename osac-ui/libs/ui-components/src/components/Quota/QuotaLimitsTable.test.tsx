/* eslint-disable @typescript-eslint/no-unsafe-assignment -- Vitest matcher generics are untyped. */
import { create } from '@bufbuild/protobuf';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  QuotaDefaultLimitSchema,
  type QuotaLimit,
  QuotaLimitSchema,
  QuotaScope,
  type QuotaUsageDimension,
  QuotaUsageDimensionSchema,
  ServiceTier,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import QuotaLimitsTable from './QuotaLimitsTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaLimits: vi.fn(),
  useQuotaDefaults: vi.fn(),
  useCreateQuotaLimit: vi.fn(),
  useUpdateQuotaLimit: vi.fn(),
  useDeleteQuotaLimit: vi.fn(),
  useEnabledQuotaServices: vi.fn(),
}));

const HOST_DIMENSION = 'bare_metal.instances.worker-x';

const dimension = (id: string, limit: number, usage: number): QuotaUsageDimension =>
  create(QuotaUsageDimensionSchema, { dimension: id, limit: BigInt(limit), usage: BigInt(usage) });

const limit = (
  project: string,
  dimensionId: string,
  value: number,
  scope: QuotaScope,
): QuotaLimit =>
  create(QuotaLimitSchema, {
    id: `limit-${project}-${dimensionId}`,
    metadata: { name: dimensionId, tenant: 'tenant1', project },
    spec: { dimension: dimensionId, value: BigInt(value), scope },
  });

const tenantUsage = [dimension('compute.vcpus', 24, 8), dimension(HOST_DIMENSION, 4, 1)];
const tenantLimits = [
  limit('', 'compute.vcpus', 24, QuotaScope.TENANT),
  limit('', HOST_DIMENSION, 4, QuotaScope.TENANT),
];
const defaults = [
  create(QuotaDefaultLimitSchema, {
    id: 'default-vcpus',
    metadata: { name: 'compute-vcpus' },
    spec: { dimension: 'compute.vcpus', value: 10n },
  }),
  create(QuotaDefaultLimitSchema, {
    id: 'default-hosts',
    metadata: { name: 'bare-metal' },
    spec: { dimension: HOST_DIMENSION, value: 2n },
  }),
];

// The project only reports usage for some ceiling dimensions. The table must
// still show every ceiling dimension, which is the bug this table fixes.
const projectUsage = [dimension('compute.vcpus', 20, 0), dimension(HOST_DIMENSION, 10, 0)];
const ceilings = new Map<string, bigint>([
  ['compute.vcpus', 20n],
  ['compute.memory_gib', 100n],
  ['storage.volumes', 10n],
  [HOST_DIMENSION, 10n],
]);

const createLimit = { mutateAsync: vi.fn(), isPending: false };
const updateLimit = { mutateAsync: vi.fn(), isPending: false };
const deleteLimit = { mutate: vi.fn(), reset: vi.fn(), isPending: false };

const setupMocks = (items: QuotaLimit[]) => {
  vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue([
    ServiceTier.CAAS,
    ServiceTier.VMAAS,
    ServiceTier.BMAAS,
  ]);
  vi.mocked(quotaApi.useQuotaLimits).mockReturnValue({
    data: { items },
    isLoading: false,
    isPlaceholderData: false,
    error: undefined,
  } as never);
  vi.mocked(quotaApi.useQuotaDefaults).mockReturnValue({
    data: { items: defaults },
    isLoading: false,
    error: undefined,
  } as never);
  vi.mocked(quotaApi.useCreateQuotaLimit).mockReturnValue(createLimit as never);
  vi.mocked(quotaApi.useUpdateQuotaLimit).mockReturnValue(updateLimit as never);
  vi.mocked(quotaApi.useDeleteQuotaLimit).mockReturnValue(deleteLimit as never);
  createLimit.mutateAsync.mockResolvedValue({});
  updateLimit.mutateAsync.mockResolvedValue({});
};

const renderTenant = () =>
  render(
    <TestProviders>
      <QuotaLimitsTable
        tenant="tenant1"
        project=""
        scope={QuotaScope.TENANT}
        usageDimensions={tenantUsage}
        canEdit
      />
    </TestProviders>,
  );

const renderProject = (items: QuotaLimit[] = [], usage = projectUsage) => {
  setupMocks(items);
  return render(
    <TestProviders>
      <QuotaLimitsTable
        tenant="tenant1"
        project="storefront"
        scope={QuotaScope.PROJECT}
        usageDimensions={usage}
        canEdit
        baselineLimits={ceilings}
        maxLimits={ceilings}
      />
    </TestProviders>,
  );
};

const openRowMenu = async (label: string, action: string) => {
  const user = userEvent.setup();
  await user.click(screen.getByRole('button', { name: `Actions for ${label}` }));
  await user.click(screen.getByRole('menuitem', { name: action }));
  return user;
};

describe('QuotaLimitsTable', () => {
  beforeEach(() => {
    vi.resetAllMocks();
  });

  it('shows default, override and usage for one tenant', () => {
    setupMocks(tenantLimits);
    renderTenant();

    expect(screen.getByRole('grid', { name: 'Tenant quota overrides' })).toBeInTheDocument();
    expect(screen.getByText('10 cores')).toBeInTheDocument();
    expect(screen.getByText('24 cores')).toBeInTheDocument();
    expect(screen.getByText('8 / 24 cores')).toBeInTheDocument();
    expect(screen.getByText('Bare metal (Worker X)')).toBeInTheDocument();
    expect(screen.getByText('1 / 4 hosts')).toBeInTheDocument();
  });

  it('hides the tenant rows of a disabled service tier', () => {
    setupMocks(tenantLimits);
    vi.mocked(quotaApi.useEnabledQuotaServices).mockReturnValue([
      ServiceTier.CAAS,
      ServiceTier.VMAAS,
    ]);
    renderTenant();

    expect(screen.getByText('vCPUs')).toBeInTheDocument();
    expect(screen.queryByText('Bare metal (Worker X)')).not.toBeInTheDocument();
  });

  it('lists every tenant ceiling dimension for one project', () => {
    renderProject();

    expect(screen.getByRole('grid', { name: 'Project quota limits' })).toBeInTheDocument();
    expect(screen.getByText('20 cores')).toBeInTheDocument();
    expect(screen.getByText('100 GiB')).toBeInTheDocument();
    expect(screen.getByText('10 volumes')).toBeInTheDocument();
    expect(screen.getAllByText('Inherit')).toHaveLength(4);
    expect(screen.getByText('0 / 20 cores')).toBeInTheDocument();
    // A catalog dimension the tenant has no ceiling for is not a project row.
    expect(screen.queryByText('Public IPs')).not.toBeInTheDocument();
  });

  it('creates a project limit clamped to the ceiling', async () => {
    renderProject();
    const user = await openRowMenu('vCPUs', 'Set');

    const value = screen.getByRole('textbox', { name: 'Quota limit value' });
    await user.clear(value);
    await user.type(value, '25');
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(
      screen.getByText('Maximum 20 cores allowed by the current ceiling.'),
    ).toBeInTheDocument();

    await user.clear(value);
    await user.type(value, '3');
    await user.click(screen.getByRole('button', { name: 'Create' }));

    await waitFor(() =>
      expect(createLimit.mutateAsync).toHaveBeenCalledWith({
        object: expect.objectContaining({
          metadata: expect.objectContaining({ tenant: 'tenant1', project: 'storefront' }),
          spec: expect.objectContaining({
            dimension: 'compute.vcpus',
            value: 3n,
            scope: QuotaScope.PROJECT,
          }),
        }),
      }),
    );
  });

  it('blocks a project limit on a dimension with no tenant ceiling', async () => {
    renderProject([], [...projectUsage, dimension('compute.gpu.a100', 10, 0)]);
    await openRowMenu('GPU (A100)', 'Set');

    await userEvent.setup().type(screen.getByRole('textbox', { name: 'Quota limit value' }), '1');
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    expect(
      screen.getByText(
        'This dimension has no ceiling yet. The provider must set a default or override before this project limit can take effect.',
      ),
    ).toBeInTheDocument();
  });

  it('edits a project limit with the stored version and an update mask', async () => {
    renderProject([limit('storefront', 'compute.vcpus', 3, QuotaScope.PROJECT)]);
    const user = await openRowMenu('vCPUs', 'Edit');

    const value = screen.getByRole('textbox', { name: 'Quota limit value' });
    await user.clear(value);
    await user.type(value, '8');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(updateLimit.mutateAsync).toHaveBeenCalledWith({
        object: expect.objectContaining({
          id: 'limit-storefront-compute.vcpus',
          metadata: expect.objectContaining({
            name: 'compute.vcpus',
            tenant: 'tenant1',
            project: 'storefront',
          }),
          spec: expect.objectContaining({ dimension: 'compute.vcpus', value: 8n }),
        }),
        updateMask: { paths: ['spec.value'] },
        lock: true,
      }),
    );
  });

  it('clears a project limit so the project inherits its ceiling', async () => {
    renderProject([limit('storefront', 'compute.vcpus', 3, QuotaScope.PROJECT)]);
    const user = await openRowMenu('vCPUs', 'Clear');

    const dialog = await screen.findByRole('dialog');
    expect(
      within(dialog).getByText(
        'Clearing this limit makes the project inherit its current ceiling.',
      ),
    ).toBeInTheDocument();
    await user.click(within(dialog).getByRole('button', { name: 'Clear' }));

    await waitFor(() =>
      expect(deleteLimit.mutate).toHaveBeenCalledWith(
        { id: 'limit-storefront-compute.vcpus' },
        expect.anything(),
      ),
    );
    expect(updateLimit.mutateAsync).not.toHaveBeenCalled();
  });
});
