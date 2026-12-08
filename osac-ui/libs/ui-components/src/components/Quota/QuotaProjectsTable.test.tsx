import { create } from '@bufbuild/protobuf';
import { fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  type QuotaLimit,
  QuotaLimitSchema,
  QuotaScope,
  type QuotaUsageDimension,
  QuotaUsageDimensionSchema,
  type QuotaUsageProject,
  QuotaUsageProjectSchema,
  ServiceTier,
} from '@osac/types';
import { TestProviders } from '@osac/ui-components/test-utils/TestProviders';

import { quotaResourceName } from './quotaDimensions';
import QuotaProjectsTable from './QuotaProjectsTable';
import * as quotaApi from '../../api/v1/quota';

vi.mock('../../api/v1/quota', () => ({
  useQuotaLimits: vi.fn(),
  useQuotaUsage: vi.fn(),
  useCreateQuotaLimit: vi.fn(),
  useUpdateQuotaLimit: vi.fn(),
  useDeleteQuotaLimit: vi.fn(),
  useEnabledQuotaServices: vi.fn(() => [ServiceTier.CAAS, ServiceTier.VMAAS, ServiceTier.BMAAS]),
}));

const dimension = (id: string, limit: number, usage: number): QuotaUsageDimension =>
  create(QuotaUsageDimensionSchema, {
    dimension: id,
    limit: BigInt(limit),
    usage: BigInt(usage),
  });

const project = (name: string, dimensions: QuotaUsageDimension[]): QuotaUsageProject =>
  create(QuotaUsageProjectSchema, { project: name, dimensions });

const limit = (projectName: string, dimensionId: string, value: number, version = 1): QuotaLimit =>
  create(QuotaLimitSchema, {
    id: `limit-${projectName}-${dimensionId}`,
    metadata: {
      name: quotaResourceName(dimensionId),
      tenant: 'test-tenant',
      project: projectName,
      version,
    },
    spec: { dimension: dimensionId, value: BigInt(value), scope: QuotaScope.PROJECT },
  });

const projects: QuotaUsageProject[] = [
  project('ml-project', [
    dimension('compute.vcpus', 24, 14),
    dimension('compute.memory_gib', 96, 48),
    dimension('compute.gpu.h100', 1, 0),
    dimension('images.count', 12, 5),
  ]),
  project('ml-project.edge', [
    dimension('compute.vcpus', 24, 4),
    dimension('compute.memory_gib', 96, 16),
    dimension('compute.gpu.h100', 0, 0),
    dimension('images.count', 4, 1),
  ]),
  project('ml-dev-team', [
    dimension('compute.vcpus', 64, 50),
    dimension('compute.memory_gib', 256, 40),
    dimension('images.count', 10, 4),
  ]),
  project('critical-project', [dimension('compute.vcpus', 64, 60)]),
  project('fraud-detection', [dimension('compute.vcpus', 64, 70)]),
];

const limits: QuotaLimit[] = [
  limit('ml-project', 'compute.vcpus', 24, 3),
  limit('ml-project', 'compute.memory_gib', 96, 2),
];

const usage = {
  dimensions: [
    dimension('compute.vcpus', 64, 0),
    dimension('compute.memory_gib', 256, 0),
    dimension('compute.gpu.h100', 1, 0),
    dimension('images.count', 12, 0),
  ],
  projects,
};

const renderTable = () =>
  render(
    <TestProviders>
      <QuotaProjectsTable tenant="test-tenant" projects={projects} />
    </TestProviders>,
  );

describe('QuotaProjectsTable', () => {
  const createLimit = { mutateAsync: vi.fn(), isPending: false };
  const updateLimit = { mutateAsync: vi.fn(), isPending: false };
  const deleteLimit = { mutateAsync: vi.fn(), isPending: false };

  beforeEach(() => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    vi.mocked(quotaApi.useQuotaLimits).mockReturnValue({
      data: { items: limits },
      error: undefined,
    } as unknown as ReturnType<typeof quotaApi.useQuotaLimits>);
    vi.mocked(quotaApi.useQuotaUsage).mockReturnValue({
      data: usage,
    } as unknown as ReturnType<typeof quotaApi.useQuotaUsage>);
    vi.mocked(quotaApi.useCreateQuotaLimit).mockReturnValue(
      createLimit as unknown as ReturnType<typeof quotaApi.useCreateQuotaLimit>,
    );
    vi.mocked(quotaApi.useUpdateQuotaLimit).mockReturnValue(
      updateLimit as unknown as ReturnType<typeof quotaApi.useUpdateQuotaLimit>,
    );
    vi.mocked(quotaApi.useDeleteQuotaLimit).mockReturnValue(
      deleteLimit as unknown as ReturnType<typeof quotaApi.useDeleteQuotaLimit>,
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it('renders one row per project with nested labels, statuses and steppers', () => {
    renderTable();

    expect(screen.getByRole('grid', { name: 'Project quotas' })).toBeInTheDocument();
    expect(screen.getByText('ml-project')).toBeInTheDocument();
    const nestedName = screen.getByText('ml-project.edge');
    expect(nestedName.closest('td')).toHaveTextContent('— ml-project.edge');
    expect(screen.getByText('Parent: ml-project')).toBeInTheDocument();

    expect(screen.getAllByText('OK')).toHaveLength(2);
    expect(screen.getByText('Near limit')).toBeInTheDocument();
    expect(screen.getByText('Critical')).toBeInTheDocument();
    expect(screen.getByText('Over limit')).toBeInTheDocument();

    expect(screen.getByLabelText('vCPUs limit for ml-project')).toHaveValue('24');
    expect(screen.getByLabelText('Memory limit for ml-project')).toHaveValue('96');
    expect(screen.getByLabelText('vCPUs limit for ml-project.edge')).toHaveValue('');
    expect(screen.getAllByPlaceholderText('Inherit').length).toBeGreaterThan(0);

    expect(screen.getByText('14 used / limit 24')).toBeInTheDocument();
    expect(screen.getByText('4 used / limit 24')).toBeInTheDocument();
    expect(screen.getByText('5 used / limit 12')).toBeInTheDocument();
    expect(screen.getAllByText('H100: 0/1').length).toBeGreaterThan(0);

    expect(
      screen.getAllByRole('button', { name: 'Decrease vCPUs limit for ml-project' }),
    ).toHaveLength(1);
    expect(
      screen.getAllByRole('button', { name: 'Increase vCPUs limit for ml-project' }),
    ).toHaveLength(1);
  });

  it('saves an edited limit after the debounce with lock and the spec.value mask', async () => {
    updateLimit.mutateAsync.mockResolvedValue({});
    renderTable();

    fireEvent.change(screen.getByLabelText('vCPUs limit for ml-project'), {
      target: { value: '30' },
    });
    expect(updateLimit.mutateAsync).not.toHaveBeenCalled();

    await vi.advanceTimersByTimeAsync(800);

    expect(updateLimit.mutateAsync).toHaveBeenCalledWith({
      object: {
        id: 'limit-ml-project-compute.vcpus',
        metadata: {
          name: quotaResourceName('compute.vcpus'),
          tenant: 'test-tenant',
          project: 'ml-project',
          version: 3,
        },
        spec: { dimension: 'compute.vcpus', value: 30n },
      },
      updateMask: { paths: ['spec.value'] },
      lock: true,
    });
  });

  it('creates a missing limit under the deterministic quota name', async () => {
    createLimit.mutateAsync.mockResolvedValue({ object: undefined });
    renderTable();

    fireEvent.change(screen.getByLabelText('vCPUs limit for ml-project.edge'), {
      target: { value: '8' },
    });
    await vi.advanceTimersByTimeAsync(800);

    expect(createLimit.mutateAsync).toHaveBeenCalledWith({
      object: {
        metadata: {
          name: quotaResourceName('compute.vcpus'),
          tenant: 'test-tenant',
          project: 'ml-project.edge',
        },
        spec: { dimension: 'compute.vcpus', value: 8n, scope: QuotaScope.PROJECT },
      },
    });
    expect(updateLimit.mutateAsync).not.toHaveBeenCalled();
  });

  it('clears an own limit so the project inherits its ceiling', async () => {
    deleteLimit.mutateAsync.mockResolvedValue({});
    renderTable();

    fireEvent.change(screen.getByLabelText('vCPUs limit for ml-project'), {
      target: { value: '' },
    });
    await vi.advanceTimersByTimeAsync(800);

    expect(deleteLimit.mutateAsync).toHaveBeenCalledWith({
      id: 'limit-ml-project-compute.vcpus',
    });
  });

  it('clamps an edit to the parent project ceiling', async () => {
    createLimit.mutateAsync.mockResolvedValue({ object: undefined });
    renderTable();

    fireEvent.change(screen.getByLabelText('vCPUs limit for ml-project.edge'), {
      target: { value: '999' },
    });
    await vi.advanceTimersByTimeAsync(800);

    expect(createLimit.mutateAsync).toHaveBeenCalledWith({
      object: {
        metadata: {
          name: quotaResourceName('compute.vcpus'),
          tenant: 'test-tenant',
          project: 'ml-project.edge',
        },
        spec: { dimension: 'compute.vcpus', value: 24n, scope: QuotaScope.PROJECT },
      },
    });
  });

  it('shows the server rejection under the cell', async () => {
    updateLimit.mutateAsync.mockRejectedValue(new Error('limit exceeds the tenant ceiling'));
    renderTable();

    fireEvent.change(screen.getByLabelText('vCPUs limit for ml-project'), {
      target: { value: '30' },
    });
    await vi.advanceTimersByTimeAsync(800);

    expect(
      await screen.findByText('Could not save: limit exceeds the tenant ceiling'),
    ).toBeInTheDocument();
  });
});
